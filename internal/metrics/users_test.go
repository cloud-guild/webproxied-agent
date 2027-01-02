package metrics

import "testing"

func TestTemplateUsers(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"sudo[1]: pam_unix(sudo:session): session opened for user root(uid=0) by yamada(uid=1000)", "sudo[<n>]: pam_unix(sudo:session): session opened for user <user>(uid=<n>) by <user>(uid=<n>)"},
		{"sshd[1]: pam_unix(sshd:session): session opened for user yamada by (uid=0)", "sshd[<n>]: pam_unix(sshd:session): session opened for user <user> by (uid=<n>)"},
		{"CRON[1]: (yamada) CMD (/usr/bin/php x)", "CRON[<n>]: (<user>) CMD (<str>"},
		{"crontab[1]: (yamada) LIST (yamada)", "crontab[<n>]: (<user>) LIST (<user>)"},
		{"cron[1]: (yamada) RELOAD (crontabs/yamada)", "cron[<n>]: (<user>) RELOAD (crontabs/<user>)"},
		{"sshd[1]: Disconnected from authenticating user yamada 2001:db8::1 port 1 [preauth]", "sshd[<n>]: Disconnected from authenticating user <user> <ip> port <n> [preauth]"},
		{"sshd[1]: User yamada from 192.0.2.1 not allowed because not listed in AllowUsers", "sshd[<n>]: User <user> from <ip> not allowed because not listed in AllowUsers"},
		{"sshd[1]: error: maximum authentication attempts exceeded for yamada from 192.0.2.1 port 1 ssh2 [preauth]", "sshd[<n>]: error: maximum authentication attempts exceeded for <user> from <ip> port <n> ssh2 [preauth]"},
		{"sshd[1]: error: maximum authentication attempts exceeded for invalid user yamada x from 192.0.2.1 port 1", "sshd[<n>]: error: maximum authentication attempts exceeded for invalid user <user> from <ip> port <n>"},
		{"sshd[1]: Invalid user yamada P@ssw0rd from 192.0.2.1 port 1", "sshd[<n>]: Invalid user <user> from <ip> port <n>"},
		{"sshd[1]: Failed password for invalid user a from b from 192.0.2.1 port 1", "sshd[<n>]: Failed password for invalid user <user> from <ip> port <n>"},
		{"sshd[1]: Connection closed by invalid user yamada x 192.0.2.1 port 1 [preauth]", "sshd[<n>]: Connection closed by invalid user <user> <ip> port <n> [preauth]"},
		{"passwd[1]: pam_unix(passwd:chauthtok): password changed for yamada", "passwd[<n>]: pam_unix(passwd:chauthtok): password changed for <user>"},
		{"su[1]: (to root) yamada on pts/0", "su[<n>]: (to <user>) <user> on pts/<n>"},
		{"su[1]: Successful su for root by yamada", "su[<n>]: Successful su for <user> by <user>"},
		{"systemd[1]: Started Session 5 of User yamada.", "systemd[<n>]: Started Session <n> of User <user>"},
		{"systemd-logind[1]: New session 5 of user yamada.", "systemd-logind[<n>]: New session <n> of user <user>"},
		{"sshd[1]: User yamada not allowed because account is locked", "sshd[<n>]: User <user> not allowed because account is locked"},
		{"sshd[1]: error: PAM: Authentication failure for yamada from 192.0.2.1", "sshd[<n>]: error: PAM: Authentication failure for <user> from <ip>"},
		{"sshd[1]: Postponed publickey for yamada from 192.0.2.1 port 1 ssh2", "sshd[<n>]: Postponed publickey for <user> from <ip> port <n> ssh2"},
		{"sshd[1]: Disconnecting invalid user yamada taro 192.0.2.1 port 22: Change of username or service not allowed: (yamada,ssh-connection) -> (suzuki,ssh-connection)", "sshd[<n>]: Disconnecting invalid user <user> <ip> port <n>: Change of username or service not allowed: (<user>,ssh-connection) -> (<user>,ssh-connection)"},
		{"sudo[1]: pam_unix(sudo:auth): auth could not identify password for [yamada]", "sudo[<n>]: pam_unix(sudo:auth): auth could not identify password for [<user>]"},
		{"polkitd[1]: agent for unix-user:yamada (x)", "polkitd[<n>]: agent for unix-user:<user> (x)"},
		{"sshd[1]: pam_unix(sshd:account): account yamada has expired (account expired)", "sshd[<n>]: pam_unix(sshd:account): account <user> has expired (account expired)"},
		{"chage[1]: changed password expiry for yamada", "chage[<n>]: changed password expiry for <user>"},
		{"login[1]: LOGIN ON tty1 BY yamada", "login[<n>]: LOGIN ON tty1 BY <user>"},
		{"login[1]: FAILED LOGIN 1 FROM tty1 FOR yamada, Authentication failure", "login[<n>]: FAILED LOGIN <n> FROM tty1 FOR <user>, Authentication failure"},
		{"systemd[1]: Created slice User Slice of yamada.", "systemd[<n>]: Created slice User Slice of <user>."},
		{"systemd[1]: Created slice User Slice of UID 1000.", "systemd[<n>]: Created slice User Slice of <user>."},
		{"systemd[1]: Started User Manager for UID 1000.", "systemd[<n>]: Started User Manager for UID <n>."},
	} {
		if got := Template(tt.in, true, false, false); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
}
