package pluginid

import "testing"

func TestParseIDs(t *testing.T) {
	cases := []struct {
		in   string
		kind Kind
		want string
	}{
		{"loomos/shell", KindCore, "loomos/shell"},
		{"local/weather", KindLocal, "local/weather"},
		{"github.com/acme/weather", KindRemote, "github.com/acme/weather"},
	}
	for _, tc := range cases {
		id, err := Parse(tc.in)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", tc.in, err)
		}
		if id.Kind != tc.kind || id.String() != tc.want {
			t.Fatalf("Parse(%q) = %+v, want kind=%s id=%s", tc.in, id, tc.kind, tc.want)
		}
	}
}

func TestParseRejectsInvalidIDs(t *testing.T) {
	bad := []string{
		"",
		"weather",
		"loomos/../evil",
		"github.com/../weather",
		"github.com/Acme/weather",
		"github.com/acme/weather/extra",
		"github.com/acme",
		"loomos/weather/extra",
	}
	for _, in := range bad {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = nil error, want error", in)
		}
	}
}

func TestValidateInstallIDRejectsCore(t *testing.T) {
	id, err := Parse("loomos/shell")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateInstallID(id); err == nil {
		t.Fatal("ValidateInstallID(core) = nil, want error")
	}
}
