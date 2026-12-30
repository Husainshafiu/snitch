package link

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTokenSharedByACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if _, err := Keygen(path); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		change []string
		ok     bool
	}{
		{nil, true},
		{[]string{"+a", "everyone deny delete"}, true},
		{[]string{"+a", "everyone allow read"}, false},
		{[]string{"-N"}, true},
	} {
		if step.change != nil {
			if out, err := exec.Command("/bin/chmod", append(step.change, path)...).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		if _, err := New("wss://host", path); (err == nil) != step.ok {
			t.Errorf("after %v: %v", step.change, err)
		}
	}
}
