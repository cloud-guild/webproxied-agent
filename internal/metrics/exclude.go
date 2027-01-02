package metrics

import (
	"bytes"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// MaxExcludeUserAgents・MaxExcludeIPs は、除外の条件の数の上限（超えた分は使わない）。
	MaxExcludeUserAgents = 10
	MaxExcludeIPs        = 50
	// maxExcludeUserAgent は、User-Agent の条件の長さ（文字数）の上限（超えた条件は捨てる）。
	maxExcludeUserAgent = 255
)

// logExclude は、ログの集計から除く行の条件（WebProxied 自身の診断・監視のアクセス）。
//   - アクセスログ：クライアントのIPが prefixes のどれかに当てはまり、かつ、User-Agent が userAgents のどれかを含む行。
//   - nginx・Apache のエラーログ：クライアントのIPが prefixes のどれかに当てはまる行（エラーログに User-Agent は残らない）。
type logExclude struct {
	// userAgents は、小文字にした User-Agent の条件（部分一致）。
	userAgents []string
	prefixes   []netip.Prefix
}

// SetLogExclude は、ログの集計から除く行の条件を決める（アプリの応答の log_exclude）。
// 空の条件・長すぎる条件・IPアドレスやCIDRでない値は捨てる。
// ips が空なら、何も除かない。user_agents が空なら、アクセスログは除かない（エラーログは ips だけで除く）。
func (c *Collector) SetLogExclude(userAgents, ips []string) {
	e := &logExclude{}
	for _, ua := range userAgents {
		if len(e.userAgents) >= MaxExcludeUserAgents {
			break
		}
		if strings.TrimSpace(ua) == "" || !utf8.ValidString(ua) || utf8.RuneCountInString(ua) > maxExcludeUserAgent {
			continue
		}
		e.userAgents = append(e.userAgents, strings.ToLower(ua))
	}
	for _, ip := range ips {
		if len(e.prefixes) >= MaxExcludeIPs {
			break
		}
		if p, ok := parsePrefix(ip); ok {
			e.prefixes = append(e.prefixes, p)
		}
	}

	if len(e.prefixes) == 0 {
		e = nil
	}
	c.exclude = e
}

// parsePrefix は、IPアドレス（1つのアドレスの範囲にする）か、CIDR を読む。
func parsePrefix(s string) (netip.Prefix, bool) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, false
		}
		// IPv4 を IPv6 の形（::ffff:192.0.2.0/120）で書いた範囲は、IPv4 の範囲にする
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), true
	}

	addr, err := netip.ParseAddr(s)
	if err != nil || addr.Zone() != "" {
		return netip.Prefix{}, false
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), true
}

// match は、アクセスログの行を除くか。IPを先に比べる（多くの行は、ここで当てはまらない）。
func (e *logExclude) match(line []byte) bool {
	if e == nil || len(e.userAgents) == 0 {
		return false
	}

	ip, ok := clientIP(line)
	if !ok || !e.contains(ip) || !e.containsAll(dashAddrs(line)) {
		return false
	}

	ua, ok := userAgent(line)
	if !ok {
		return false
	}
	lower := strings.ToLower(string(ua))
	for _, want := range e.userAgents {
		if strings.Contains(lower, want) {
			return true
		}
	}

	return false
}

// contains は、IPアドレスが条件の範囲のどれかに当てはまるか。
func (e *logExclude) contains(ip netip.Addr) bool {
	for _, p := range e.prefixes {
		if p.Contains(ip) {
			return true
		}
	}

	return false
}

func (e *logExclude) containsAll(ips []netip.Addr) bool {
	for _, ip := range ips {
		if !e.contains(ip) {
			return false
		}
	}

	return true
}

// matchError は、nginx・Apache のエラーログの行を除くか。行のクライアントのIPアドレス
// （nginx の「, client: 192.0.2.4,」、Apache の「[client 192.0.2.4:5678]」）が、条件の範囲に当てはまれば除く。
// 本文（パス・リクエストの行）に同じ形の文字列を書き込んで、ほかの行を除かせられないよう、
// 行の中のすべての client が読めて、すべて当てはまるときだけ除く。
func (e *logExclude) matchError(line []byte) bool {
	if e == nil {
		return false
	}

	found := false
	for _, marker := range [][]byte{[]byte(", client: "), []byte("[client ")} {
		rest := line
		for {
			i := bytes.Index(rest, marker)
			if i < 0 {
				break
			}
			rest = rest[i+len(marker):]
			ip, ok := errorClientIP(rest, marker[0] == '[')
			if !ok || !e.contains(ip) {
				return false
			}
			found = true
		}
	}

	return found
}

// errorClientIP は、エラーログの client の後ろの値から、IPアドレスを読む。
// nginx は「192.0.2.4,」（行の終わりのこともある）、Apache は「192.0.2.4:5678]」「[2001:db8::1]:5678]」「192.0.2.4]」。
func errorClientIP(s []byte, apache bool) (netip.Addr, bool) {
	end := bytes.IndexByte(s, ',')
	if apache {
		end = bytes.IndexByte(s, ']')
		if len(s) > 0 && s[0] == '[' {
			// IPv6 は [アドレス]:ポート
			close := bytes.IndexByte(s, ']')
			if close < 0 {
				return netip.Addr{}, false
			}
			return parseClientIP(s[1:close])
		}
	}
	if end < 0 {
		if apache {
			return netip.Addr{}, false
		}
		end = len(s)
	}
	field := bytes.TrimSpace(s[:end])
	if addr, ok := parseClientIP(field); ok {
		return addr, true
	}
	if !apache {
		return netip.Addr{}, false
	}

	// Apache のポート（:5678）を除く
	if i := bytes.LastIndexByte(field, ':'); i > 0 {
		if _, err := strconv.ParseUint(string(field[i+1:]), 10, 16); err == nil {
			return parseClientIP(field[:i])
		}
	}

	return netip.Addr{}, false
}

// clientIP は、combined（common）形式の行から、クライアントのIPアドレスを読む。
// 先頭のフィールドが IP アドレスなら、それを使う。そうでなければ（log_format の先頭に、応答の時間などを足した形）、
// 日時の前の「<IP> <ident> <user> [」の並びから読む。user は、リクエストの送り手が決められる（Basic 認証のユーザー名）ため、
// 「<IP> - 」の形が並ぶときは、最初のものを使う。
//
//	0.053 0.051 - 203.0.113.77 - user [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "curl/8.0"
func clientIP(line []byte) (netip.Addr, bool) {
	if end := bytes.IndexByte(line, ' '); end > 0 {
		if addr, ok := parseClientIP(line[:end]); ok {
			return addr, true
		}
	}

	// 日時の始まり（リクエストの行の前の [ ）
	i := bytes.Index(line, []byte(`] "`))
	if i < 0 {
		return netip.Addr{}, false
	}
	open := bytes.LastIndexByte(line[:i], '[')
	if open < 1 || line[open-1] != ' ' {
		return netip.Addr{}, false
	}
	if addrs := dashAddrs(line); len(addrs) > 0 {
		return addrs[0], true
	}

	// [ の前の、user・ident を飛ばした、その前のフィールド
	rest := line[:open-1]
	for range 2 {
		sp := bytes.LastIndexByte(rest, ' ')
		if sp <= 0 {
			return netip.Addr{}, false
		}
		rest = rest[:sp]
	}
	start := bytes.LastIndexByte(rest, ' ') + 1

	return parseClientIP(rest[start:])
}

func dashAddrs(line []byte) []netip.Addr {
	end := bytes.Index(line, []byte(`] "`))
	if end < 0 {
		return nil
	}
	s := line[:end]
	if open := bytes.LastIndexByte(s, '['); open >= 0 {
		s = s[:open]
	}

	var addrs []netip.Addr
	for {
		i := bytes.Index(s, []byte(" - "))
		if i < 0 {
			return addrs
		}
		if addr, ok := parseClientIP(s[bytes.LastIndexByte(s[:i], ' ')+1 : i]); ok {
			addrs = append(addrs, addr)
		}
		s = s[i+2:]
	}
}

// parseClientIP は、フィールドを IP アドレスとして読む（ゾーンを除き、IPv6 の形の IPv4 は IPv4 にする）。
func parseClientIP(field []byte) (netip.Addr, bool) {
	if len(field) == 0 || len(field) > 64 {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(string(field))
	if err != nil {
		return netip.Addr{}, false
	}

	return addr.WithZone("").Unmap(), true
}

// userAgent は、combined 形式の行から、User-Agent（リクエストの行・状態・大きさ・リファラーの後の、引用符の中）を読む。
// User-Agent を記録しない形式（common）なら、読めない。
//
//	127.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET / HTTP/1.1" 200 2326 "-" "curl/8.0"
func userAgent(line []byte) ([]byte, bool) {
	i := bytes.Index(line, []byte(`] "`))
	if i < 0 {
		return nil, false
	}
	// リクエストの行の終わり
	end, ok := quotedEnd(line, i+2)
	if !ok {
		return nil, false
	}

	// 状態と大きさ（" 200 2326 "）
	rest := line[end+1:]
	for range 2 {
		if len(rest) == 0 || rest[0] != ' ' {
			return nil, false
		}
		rest = rest[1:]
		n := bytes.IndexByte(rest, ' ')
		if n <= 0 {
			return nil, false
		}
		rest = rest[n:]
	}

	// リファラー
	if len(rest) < 2 || rest[0] != ' ' || rest[1] != '"' {
		return nil, false
	}
	end, ok = quotedEnd(rest, 1)
	if !ok {
		return nil, false
	}

	// User-Agent
	rest = rest[end+1:]
	if len(rest) < 2 || rest[0] != ' ' || rest[1] != '"' {
		return nil, false
	}
	end, ok = quotedEnd(rest, 1)
	if !ok {
		return nil, false
	}

	return rest[2:end], true
}

// quotedEnd は、s[start] の " から始まる引用符の、終わりの " の位置を返す（\" はエスケープされた " ）。
func quotedEnd(s []byte, start int) (int, bool) {
	for j := start + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j, true
		}
	}

	return 0, false
}
