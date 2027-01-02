package metrics

import "testing"

func TestTemplateSecrets(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"access_token=abc client_secret=abc&x=1 csrf_token=abc;DB_PASSWORD=hunter2, PHPSESSID=abc session_id=abc", "access_token=<str> client_secret=<str>&x=<n> csrf_token=<str>;DB_PASSWORD=<str>, PHPSESSID=<str> session_id=<str>"},
		{"wpApiKey=abc X-Amz-Signature=abc AWS_SECRET_ACCESS_KEY=abc/def+g=", "wpApiKey=<str> X-Amz-Signature=<str> AWS_SECRET_ACCESS_KEY=<str>"},
		{`password="a b" token='c d' x`, `password=<str> token=<str> x`},
		{"[user_password] => my hunter2", "[user_password] => <str>"},
		{"[user] => x", "[user] => x"},
		{"password: hunter2 x, api_key:  abc", "password: <str> x, api_key: <str>"},
		{"Authorization: Bearer abc.def", "Authorization: <str>"},
		{"[Cookie] => a=b; c=d", "[Cookie] => <str>"},
		{"PHP Warning:  setcookie(): x", "PHP Warning: setcookie(): x"},
		{`syntax error, unexpected token ";", expecting "]" in /var/www/a.php`, `syntax error, unexpected token <str>, expecting <str> in /var/www/a.php`},
		{"a=b key= x", "a=b key= x"},
		{"Access denied for user 'x'@'localhost' (using password: YES)", "Access denied for user <str>@<str> (using password: YES)"},
		{"login failed user:yamada password:hunter2 token:abcdef", "login failed user:yamada password:<str> token:<str>"},
		{"password = hunter2 x", "password = <str> x"},
		{"[pass] => abc", "[pass] => <str>"},
		{"[password_confirmation] => abc", "[password_confirmation] => <str>"},
		{"[PHPSESSID] => abc", "[PHPSESSID] => <str>"},
		{"[compass] => north", "[compass] => north"},
		{"HTTP_AUTHORIZATION: Bearer abc", "HTTP_AUTHORIZATION: <str>"},
		{"Authorization=Bearer abc", "Authorization=<str>"},
		{"HTTP_COOKIE=a=b", "HTTP_COOKIE=<str>"},
		{"auth=Bearer Abc1 x", "auth=<str> <str> x"},
		{"pwd = hunter2", "pwd = <str>"},
		{"[credentials] => abc", "[credentials] => <str>"},
		{"PHP Fatal error:  Uncaught Error: Call to undefined method Cookie::set() in /var/www/a.php:3", "PHP Fatal error: Uncaught Error: Call to undefined method Cookie::set() in /var/www/a.php:<n>"},
		{"bearer token is missing", "bearer token is missing"},
		{"A temporary password is generated for root@localhost: a,B c;1", "A temporary password is generated for root@localhost: <str>"},
		{"pam_unix(sshd:auth): authentication failure", "pam_unix(sshd:auth): authentication failure"},
	} {
		if got := Template(tt.in, false, true, false); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
}
