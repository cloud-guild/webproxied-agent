package metrics

import "regexp"

var userForms = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`^(sudo(?:\[\d+\])?: +)\S+ :`), "$1<user> :"},
	{regexp.MustCompile(`^((?:CRON|crond?|crontab)(?:\[\d+\])?: )\([^)]*\)`), "$1(<user>)"},
	{regexp.MustCompile(`^(crontab(?:\[\d+\])?: \(<user>\) [A-Z ]+)\([^)]*\)`), "$1(<user>)"},
	{regexp.MustCompile(`\(crontabs/[^)]*\)`), "(crontabs/<user>)"},
	{regexp.MustCompile(`\b((?:Failed|Accepted) \S+ for(?: invalid user)?|[Ii]nvalid user|exceeded for(?: invalid user)?|User) .+ from `), "$1 <user> from "},
	{regexp.MustCompile(`\b(User) \S+ (not allowed because )`), "$1 <user> $2"},
	{regexp.MustCompile(`\b((?:[Aa]uthentication failure|Postponed \S+|Partial \S+) for(?: (?:invalid|illegal) user)?) .+ from `), "$1 <user> from "},
	{regexp.MustCompile(`\([^()]*,(ssh-connection)\)`), "(<user>,$1)"},
	{regexp.MustCompile(`\b(password for) \[[^\]]*\]`), "$1 [<user>]"},
	{regexp.MustCompile(`\bunix-user:[^\s)]+`), "unix-user:<user>"},
	{regexp.MustCompile(`\b(password expiry for|LOGIN ON \S+ BY|FROM \S+ FOR|added by) [^\s,]+`), "$1 <user>"},
	{regexp.MustCompile(`\b(account) \S+ (has expired)`), "$1 <user> $2"},
	{regexp.MustCompile(`\b(User Slice of) (?:UID \d+|[^\s.]+)`), "$1 <user>"},
	{regexp.MustCompile(`\b((?:by|from|Disconnecting) (?:invalid|authenticating) user) .+ (\S+ port \d)`), "$1 <user> $2"},
	{regexp.MustCompile(`\b(logname|ruser|user|USER|PWD|name|home)=[^\s;,]*`), "$1=<user>"},
	{regexp.MustCompile(`\bby [^\s(]+\(uid=`), "by <user>(uid="},
	{regexp.MustCompile(`\b(changed (?:for|by)|expired for) [^\s;:,()]+`), "$1 <user>"},
	{regexp.MustCompile(`\(to [^)]+\) \S+ on `), "(to <user>) <user> on "},
	{regexp.MustCompile(`\b(su for) \S+ by \S+`), "$1 <user> by <user>"},
	{regexp.MustCompile(`\bof User [^\s;:,()]+`), "of User <user>"},
	{regexp.MustCompile(`\buser [^\s;:,()]+`), "user <user>"},
}

func maskUsers(s string) string {
	for _, form := range userForms {
		s = form.re.ReplaceAllString(s, form.repl)
	}
	return s
}
