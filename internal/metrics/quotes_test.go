package metrics

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTemplateQuotes(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`VALUES ('It\'s Yamada Taro', 'Shibuya', 'x')`, `VALUES (<str>, ...)`},
		{`VALUES ('It''s Yamada', 'Shibuya')`, `VALUES (<str>, ...)`},
		{`VALUES ('It's Yamada', 'Shibuya')`, `VALUES (<str>, ...)`},
		{`VALUES ('「it\'s」', '山田太郎', '東京都')`, `VALUES (<str>, ...)`},
		{`VALUES ('C:\', 'Yamada')`, `VALUES (<str>)`},
		{`VALUES (N'Yamada Taro', _utf8mb4'Shibuya', x'4142', '')`, `VALUES (N<str>, _utf8mb4<str>, x<str>, ...)`},
		{`near ''Yamada'' at line 1`, `near <str> at line <n>`},
		{`near ''山田', 'Shibuya')' at line 1`, `near <str>, ...)<str>`},
		{`near 'Yamada'' at line 1`, `near <str>`},
		{`syntax error, unexpected ''foo'' (T_STRING), expecting ')' in /var/www/a.php`, `syntax error, unexpected <str> (T_STRING), expecting <str> in /var/www/a.php`},
		{`FastCGI sent in stderr: "PHP message: Uncaught Exception: member Yamada Taro`, `FastCGI sent in stderr: <str>`},
		{`a "it's Yamada" b 'say "x" Taro' c`, `a <str> b <str> c`},
		{`a "x \" Yamada" b`, `a <str> b`},
		{`request: "GET /a"Yamada HTTP/1.1", host: "example.com"`, `request: "GET /a"Yamada HTTP/<n>", host: <str>`},
		{`request: "GET /a/123?x=1`, `request: "GET /a/<n>"`},
		{`open() "/var/www/a.php`, `open() <str>`},
		{`name="Yamada Taro" city="Shibuya" x`, `name=<str> city=<str> x`},
		{`WHERE name = "YAMADA TARO"`, `WHERE name = <str>`},
		{`FastCGI sent in stderr: "PHP message: Order "A-1" failed for customer Yamada Taro in Shibuya" while reading response header from upstream, client: 192.0.2.1, request: "POST /a HTTP/1.1"`, `FastCGI sent in stderr: <str> while reading response header from upstream, client: <ip>, request: "POST /a HTTP/<n>"`},
		{`FastCGI sent in stderr: "a "b" Yamada", client: 192.0.2.1`, `FastCGI sent in stderr: <str>, client: <ip>`},
		{`Got error 'PHP message: a 'b' Yamada'`, `Got error <str>`},
		{`can't don't I'm users' x`, `can't don't I'm users' x`},
		{strings.Repeat(`"/a" `, maxKeptQuotes+1), strings.Repeat(`"/a" `, maxKeptQuotes) + `<str>`},
	} {
		if got := Template(tt.in, false, true, false); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
	if got := Template(`WHERE a LIKE'Yamada' AND b="it's"`, false, false, true); got != `WHERE a LIKE<str> AND b=<str>` {
		t.Errorf("got %q", got)
	}
}

func TestTemplateQuotesSQL(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"INSERT INTO a VALUES ('token=abc', '山田太郎', '東京都渋谷区');", "INSERT INTO a VALUES (<str>, ...);"},
		{"INSERT INTO a VALUES ('https://example.com/?key=abc', '山田太郎');", "INSERT INTO a VALUES (<str>, ...);"},
		{`INSERT INTO a VALUES ('password: x\'', '(株)山田');`, "INSERT INTO a VALUES (<str>, ...);"},
		{"/* don't cache */ SELECT * FROM a WHERE b='(株)山田' AND c='東京';", "/* don't cache */ SELECT * FROM a WHERE b=<str> AND c=<str>;"},
		{"SELECT * FROM a WHERE b = '山田'AND c = '(株)東京' AND d = ' 大阪';", "SELECT * FROM a WHERE b = <str>AND c = <str> AND d = <str>;"},
		{"SELECT * FROM a WHERE b = '''Yamada''' OR c=''OR d='Taro'", "SELECT * FROM a WHERE b = <str> OR c=<str>OR d=<str>"},
		{"SELECT * FROM a WHERE b LIKE'%山田%' OR c IN('東京','大阪')", "SELECT * FROM a WHERE b LIKE<str> OR c IN(<str>, ...)"},
	} {
		if got := Template(tt.in, false, false, true); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
}

func TestPatternsOpenedAtEnd(t *testing.T) {
	for _, tt := range []struct{ software, line string }{
		{"mariadb", "2026-12-07T10:00:01.123456+09:00 5 [Warning] found\n"},
		{"mariadb", "2026-12-07T10:00:01.123456Z 5 [Warning] found\n"},
		{"mariadb", "2026-12-07  9:05:01 5 [Warning] found\n"},
		{"mariadb", "261207  9:05:01 [Warning] found\n"},
		{"php", "[07-Dec-2026 10:00:00 UTC] PHP Warning:  found\n"},
		{"php", "[2026-12-07 10:00:00] PHP Warning:  found\n"},
		{"php", "PHP Warning:  found\n"},
	} {
		c, dir, now := setupLogs(t)
		path := filepath.Join(dir, "error.log")
		appendLog(t, path, tt.line)
		c.SetLogs([]LogSpec{{Path: path, Software: tt.software, Kind: "error"}})
		c.Collect(t.Context())
		appendLog(t, path, tt.line)
		*now = now.Add(time.Minute)
		if got := mustJSON(t, c.Collect(t.Context()).Logs[0].Patterns); !strings.Contains(got, `found","level":"warning","count":1`) {
			t.Errorf("%q: %s", tt.line, got)
		}
	}
}

func TestPatternsOpenedInsideQuote(t *testing.T) {
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "slow.log")
	appendLog(t, path, "# Time: 1\nINSERT INTO a VALUES ('x\n")
	c.SetLogs([]LogSpec{{Path: path, Software: "mariadb", Kind: "slow"}})
	appendLog(t, path, "Yamada Taro');\n# Time: 2\nSELECT 'y';\n")
	*now = now.Add(time.Minute)
	got := mustJSON(t, c.Collect(t.Context()).Logs[0].Patterns)
	if strings.Contains(got, "Yamada") || !strings.Contains(got, "SELECT") {
		t.Fatalf("got %s", got)
	}
}

func TestPatternsAcrossLines(t *testing.T) {
	for name, tt := range map[string]struct {
		software, kind string
		lines          []string
		want           string
	}{
		"スロークエリ": {"mariadb", "slow", []string{
			"UPDATE wp_posts SET post_content = 'お客様各位",
			"山田太郎様 暗証は himitsu です",
			"# 見出し",
			"use himitsu;",
			"it\\'s himitsu",
			"' WHERE ID = 3;",
			"SELECT 1;",
		}, `[{"template":"<str> WHERE ID = <n>;","level":null,"count":1},{"template":"SELECT <n>;","level":null,"count":1},{"template":"UPDATE wp_posts SET post_content = <str>","level":null,"count":1}]`},
		"次の記録で戻る": {"mariadb", "slow", []string{
			"SELECT 'himitsu",
			"himitsu",
			"# User@Host: app[app] @ localhost []",
			"SELECT 1;",
		}, `[{"template":"SELECT <n>;","level":null,"count":1},{"template":"SELECT <str>","level":null,"count":1}]`},
		"長すぎる行の後": {"mariadb", "slow", []string{
			"INSERT INTO a VALUES ('" + strings.Repeat("x", maxLine),
			"himitsu",
			"# Time: 261207 10:00:00",
			"SELECT 1;",
		}, `[{"template":"SELECT <n>;","level":null,"count":1}]`},
		"PHP": {"php", "error", []string{
			"[07-Dec-2026 10:00:00 UTC] PHP Warning:  query failed: INSERT INTO a VALUES ('x",
			"himitsu",
			"y') in /var/www/a.php on line 3",
			"[07-Dec-2026 10:00:01 UTC] PHP Warning:  near 'x",
			"himitsu",
			"[07-Dec-2026 10:00:02 UTC] PHP Warning:  z",
		}, `[{"template":"<str>) in /var/www/a.php on line <n>","level":null,"count":1},{"template":"PHP Warning: near <str>","level":"warning","count":1},{"template":"PHP Warning: query failed: INSERT INTO a VALUES (<str>","level":"warning","count":1},{"template":"PHP Warning: z","level":"warning","count":1}]`},
		"MariaDB のエラー": {"mariadb", "error", []string{
			"Query (0x7f0000000000): INSERT INTO a VALUES ('x",
			"himitsu",
			"2026-12-07 10:00:02 5 [Warning] z",
		}, `[{"template":"Query (<hex>): INSERT INTO a VALUES (<str>","level":null,"count":1},{"template":"z","level":"warning","count":1}]`},
	} {
		if got := patternsOf(t, tt.software, tt.kind, tt.lines...); got != tt.want {
			t.Errorf("%s\n got  %s\n want %s", name, got, tt.want)
		}
	}
}

func TestPatternsAcrossCollects(t *testing.T) {
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "slow.log")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{{Path: path, Software: "mariadb", Kind: "slow"}})
	appendLog(t, path, "UPDATE a SET b = 'x\n")
	c.Collect(t.Context())
	appendLog(t, path, "himitsu\n' WHERE c = 1;\n")
	*now = now.Add(time.Minute)
	if got := mustJSON(t, c.Collect(t.Context()).Logs[0].Patterns); strings.Contains(got, "himitsu") || !strings.Contains(got, "WHERE c") {
		t.Fatalf("got %s", got)
	}
}

func FuzzMaskQuotedValue(f *testing.F) {
	for _, v := range []string{"it's", `\`, `"`, "山田'", "''", `\'x`, "a', 'b"} {
		f.Add(v, v)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		const secret = "zqHIMITSUqz"
		if strings.ContainsAny(a+b, "\n") || len(a)+len(b) > 500 {
			t.Skip()
		}
		for quote, escape := range map[string]*strings.Replacer{
			"'": strings.NewReplacer(`\`, `\\`, `'`, `\'`),
			`"`: strings.NewReplacer(`\`, `\\`, `"`, `\"`),
		} {
			line := "INSERT INTO t VALUES (" + quote + escape.Replace(a+secret) + quote + ", 1, " + quote + escape.Replace(secret+b) + quote + ");"
			for _, sql := range []bool{true, false} {
				if got := Template(line, false, false, sql); strings.Contains(got, secret) {
					t.Fatalf("%q\n got %q", line, got)
				}
			}
			if openQuote([]byte(line), true) != 0 {
				t.Fatalf("閉じた引用符を、開いたままとみなす: %q", line)
			}
		}
	})
}
