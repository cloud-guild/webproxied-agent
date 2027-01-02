package apps

import (
	"testing"
	"time"
)

func FuzzParsers(f *testing.F) {
	for _, s := range []string{
		"", "@", "\"@\":\n  version \"1\"\n", "# yarn lockfile v1\n\"a@npm:@\":\n  version \"1\"\n", "__metadata:\n\"a@npm:b@^1\":\n  version: 1\n  resolution: \"a@npm:\"\n",
		"lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      a:\n        version: /@\npackages:\n  '@':\n    dev: true\n",
		`{"lockfileVersion":3,"packages":{"node_modules/":{"version":"1"}}}`,
		`{"packages":[{"name":"a/b","version":"v1"}],"packages-dev":null}`,
		"/*\nPlugin Name: a\nVersion: 1 */", "<?php $wp_version = '7.0';",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m := ParsePackageJSON(data)
		var all []Package
		for _, parse := range []func([]byte, npmManifest) ([]Package, error){ParsePackageLock, ParseYarnLock, ParsePnpmLock} {
			list, _ := parse(data, m)
			all = append(all, list...)
		}
		list, _ := ParseComposerLock(data, data)
		finish(append(all, list...), 10)
		ParseWPVersion(data)
		ParseWPHeader(data, "Version")
	})
}

func FuzzWebConfig(f *testing.F) {
	for _, s := range []string{
		"", "server { root /a; server_name a.example; access_log /var/log/nginx/a.log main; }", "${", "\"\\", "a\\", "{{{}}}}",
		"<VirtualHost *:80>\nServerName a\\\nb\nCustomLog \"/var/log/a\" combined\n</VirtualHost>\n<\n</\n", "[www]\nerror_log = \"\n[]\n=\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &state{cache: map[string]*markers{}, root: t.TempDir(), deadline: time.Now().Add(time.Minute)}
		n := &nginxReader{fsys: s, files: newConfigFiles(s), formats: map[string]string{}}
		pos := 0
		n.walk(parseNginx(nginxTokens(data), &pos, 0), 0, nil)
		write(t, s.sys("/etc/apache2/apache2.conf"), string(data))
		write(t, s.sys("/etc/apache2/envvars"), string(data))
		(&apacheReader{fsys: s}).read()
		readINI(data)
	})
}
