package tools

import (
	"testing"
)

func TestClassifyShellReadOnly(t *testing.T) {
	tests := []struct {
		command     string
		wantVerdict ShellVerdict
	}{
		// Read-only built-ins
		{"ls -l /tmp", VerdictReadOnly},
		{"cat /etc/passwd", VerdictReadOnly},
		{"test -f /tmp/done", VerdictReadOnly},
		{"[ -f /tmp/done ]", VerdictReadOnly},
		{"kill -0 1234", VerdictMutating},
		{"journalctl -u nginx --since '1 hour ago'", VerdictReadOnly},
		{"systemctl status sshd", VerdictReadOnly},
		{"systemctl is-active docker", VerdictReadOnly},

		// Unknown (requires confirmation)
		{"some-unknown-command", VerdictUnknown},
		{"python script.py", VerdictUnknown},
		{"sudo ls /root", VerdictUnknown}, // sudo downgrades
		{"bash -c 'echo hi'", VerdictUnknown},

		// Mutating
		{"rm -rf /tmp/foo", VerdictMutating},
		{"systemctl restart nginx", VerdictMutating},
		{"systemctl stop sshd", VerdictMutating},
		{"systemctl daemon-reload", VerdictMutating},
		{"systemctl enable foo", VerdictMutating},
		{"docker run -it ubuntu bash", VerdictMutating},
		{"docker rm foo", VerdictMutating},
		{"git commit -m 'hi'", VerdictMutating},
		{"git push origin main", VerdictMutating},
		{"apt-get install nginx", VerdictMutating},
		{"npm install", VerdictMutating},

		// Redirections
		{"ls -l > out.txt", VerdictMutating},
		{"cat foo >> bar", VerdictMutating},
		{"echo hi 2> err.txt", VerdictMutating},
		{"echo hi &> out.txt", VerdictMutating},
		{"ls -la >&out.txt", VerdictMutating}, // bash >&word with a non-descriptor word writes a file
		{"ls -la >& out.txt", VerdictMutating},
		{"ls -la 1>&2 >> log.txt", VerdictMutating},

		// Descriptor duplication and device sinks write no file.
		{"ls -la /tmp 2>&1", VerdictReadOnly},
		{"ls -la /tmp >&2", VerdictReadOnly},
		{"ls -la /tmp 2>&-", VerdictReadOnly},
		{"ls -la /tmp 2>/dev/null", VerdictReadOnly},
		{"ls -la /tmp 2> /dev/null", VerdictReadOnly},
		{"ls -la /tmp &>/dev/null", VerdictReadOnly},
		{"ls /tmp 2>/dev/null; cat /etc/hostname", VerdictReadOnly},
		{"find /tmp -type f 2>/dev/null | head -50", VerdictReadOnly},

		// Pipes and Subshells
		{"ls | grep foo", VerdictReadOnly},
		{"cat foo.sh | bash", VerdictUnknown},
		{"ls | tee out.txt", VerdictUnknown},
		{"echo $(whoami)", VerdictUnknown},
		{"echo `whoami`", VerdictUnknown},

		// Sed and Find
		{"sed 's/a/b/' foo.txt", VerdictReadOnly},
		{"sed -i 's/a/b/' foo.txt", VerdictMutating},
		{"find . -name '*.go'", VerdictReadOnly},
		{"find . -name '*.go' -delete", VerdictMutating},
		{"find . -name '*.go' -exec rm {} \\;", VerdictMutating},

		// Validators
		{"nginx -t", VerdictReadOnly},
		{"sshd -t", VerdictReadOnly},
		{"visudo -c", VerdictReadOnly},

		// SQL
		{"psql -c 'SELECT * FROM users'", VerdictReadOnly},
		{"mysql -e 'SHOW TABLES'", VerdictReadOnly},
		{"sqlite3 db.sqlite 'EXPLAIN QUERY PLAN SELECT 1'", VerdictReadOnly},
		{"psql -c 'DELETE FROM users'", VerdictUnknown},                        // Doesn't start with SELECT/SHOW/EXPLAIN
		{"psql -c 'SELECT * FROM users; DELETE FROM admins'", VerdictMutating}, // Contains DELETE
		{"psql -c 'EXPLAIN ANALYZE DELETE FROM users'", VerdictMutating},       // EXPLAIN ANALYZE is mutating
		{"mysql -e 'SELECT * INTO backup FROM users'", VerdictMutating},        // Contains INTO
		{"psql -f script.sql", VerdictUnknown},                                 // -f is unknown

		// Tokenizer bypass regressions: unspaced redirects/separators, newlines, process substitution, unclosed quotes
		{"echo hi>out.txt", VerdictMutating},
		{"ls>>out.txt", VerdictMutating},
		{"ls /tmp;rm -rf /", VerdictMutating},
		{"ls&&rm -rf /", VerdictMutating},
		{"cat foo|bash", VerdictUnknown},
		{"ls\nrm -rf /", VerdictMutating},
		{"ls\npwd", VerdictReadOnly},
		{"diff <(ls) <(pwd)", VerdictUnknown},
		{"cat <(ls) >(tee out.txt)", VerdictUnknown},
		{`echo "unclosed`, VerdictUnknown},
		{`grep "a>b" file.txt`, VerdictReadOnly},
		{`rg 'foo;bar' src/`, VerdictReadOnly},

		// Expanded git rules
		{"git -C /repo log -5", VerdictReadOnly},
		{"git -C /repo push origin main", VerdictMutating},
		{"git rev-parse --abbrev-ref HEAD", VerdictReadOnly},
		{"git describe --tags", VerdictReadOnly},
		{"git ls-files", VerdictReadOnly},
		{"git branch", VerdictReadOnly},
		{"git branch -a --contains main", VerdictReadOnly},
		{"git branch feature-x", VerdictMutating},
		{"git branch -D feature-x", VerdictMutating},
		{"git tag", VerdictReadOnly},
		{"git tag -l 'v0.*'", VerdictReadOnly},
		{"git tag v1.0", VerdictMutating},
		{"git config --list", VerdictReadOnly},
		{"git config --get user.email", VerdictReadOnly},
		{"git config user.email a@b.com", VerdictUnknown},
		{"git config --unset user.email", VerdictMutating},

		// POSIX inspection & flag-guarded tools
		{"cat foo.json | jq '.items[]'", VerdictReadOnly},
		{"yq '.services' compose.yaml", VerdictReadOnly},
		{"yq -i '.a = 1' compose.yaml", VerdictMutating},
		{"sort -u items.txt", VerdictReadOnly},
		{"sort -o out.txt items.txt", VerdictMutating},
		{"base64 -d payload.b64", VerdictReadOnly},
		{"base64 -o out.bin in.b64", VerdictMutating},
		{"env", VerdictUnknown},
		{"printenv HOME", VerdictUnknown},

		// BigQuery CLI (bq)
		{"bq ls example-proj:reports", VerdictReadOnly},
		{"bq show --format=prettyjson example-proj:reports.v1", VerdictReadOnly},
		{"bq head -n 10 dataset.table", VerdictReadOnly},
		{"bq rm -t dataset.table", VerdictMutating},
		{"bq query --dry_run --use_legacy_sql=false 'SELECT 1'", VerdictReadOnly},
		{"bq query 'SELECT COUNT(*) FROM t'", VerdictUnknown},
		{"bq query 'DELETE FROM dataset.table WHERE true'", VerdictMutating},
		{"bq query --destination_table=d.t 'SELECT 1'", VerdictMutating},

		// gcloud CLI
		{"gcloud compute instances list --project=my-proj", VerdictReadOnly},
		{"gcloud projects describe example-proj", VerdictReadOnly},
		{"gcloud run services describe api --region=us-central1", VerdictReadOnly},
		{"gcloud compute instances delete vm-1 --zone=us-central1-a", VerdictMutating},
		{"gcloud compute ssh vm-1", VerdictMutating},
		{"gcloud auth print-access-token", VerdictUnknown},
		{"gcloud auth list", VerdictUnknown},

		// GitHub CLI (gh)
		{"gh status", VerdictReadOnly},
		{"gh pr list --state open", VerdictReadOnly},
		{"gh issue view 42", VerdictReadOnly},
		{"gh pr merge 42", VerdictMutating},
		{"gh issue close 42", VerdictMutating},
		{"gh api repos/org/repo", VerdictUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			gotVerdict, _ := ClassifyShellReadOnly(tt.command)
			if gotVerdict != tt.wantVerdict {
				t.Errorf("ClassifyShellReadOnly(%q) = %v, want %v", tt.command, gotVerdict, tt.wantVerdict)
			}
		})
	}
}
