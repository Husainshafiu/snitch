package inspect

import "testing"

func TestSystemDomain(t *testing.T) {
	rows, err := Services(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("launchd system service list is empty")
	}
}
