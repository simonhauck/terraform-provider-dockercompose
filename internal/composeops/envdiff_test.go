package composeops

import (
	"strings"
	"testing"
)

func TestDescribeEnvChange(t *testing.T) {
	desired := map[string]string{"LEVEL": "info", "PASSWORD": "secret-old", "URL": "db://secret-old@db"}
	const path = "/srv/app/.env"

	for name, tt := range map[string]struct {
		onHost string
		want   string
	}{
		"changed values": {
			"LEVEL='secret-new'\nPASSWORD='secret-new'\nURL='db://secret-old@db'\n",
			path + " was modified (changed: LEVEL, PASSWORD)",
		},
		"removed variable": {
			"LEVEL='info'\nPASSWORD='secret-old'\n",
			path + " was modified (removed: URL)",
		},
		// A broken edit can turn part of a value into a name, so names that
		// are not in the configuration are only counted.
		"unknown variable": {
			"LEVEL='info'\nPASSWORD='secret-old'\nURL='db://secret-old@db'\nsecret_part=\n",
			path + " was modified (1 variable not in the configuration)",
		},
		"everything at once": {
			"LEVEL='debug'\nPASSWORD='secret-old'\nsecret_a=1\nsecret_b=2\n",
			path + " was modified (changed: LEVEL; removed: URL; 2 variables not in the configuration)",
		},
		"only formatting": {
			"# secret-comment\nURL=db://secret-old@db\nPASSWORD=secret-old\nLEVEL=info\n",
			path + " was modified (same values)",
		},
		// The parser quotes the offending line in its error.
		"unparsable": {
			"LEVEL='info'\nPASSWORD='secret-unterminated\n",
			path + " was modified (cannot be parsed)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := describeEnvChange(path, []byte(tt.onHost), desired)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			if strings.Contains(got, "secret") {
				t.Errorf("leaks file contents: %q", got)
			}
		})
	}
}
