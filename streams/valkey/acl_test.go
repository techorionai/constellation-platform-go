package valkey_test

import (
	"strings"
	"testing"

	streamsvalkey "github.com/techorionai/constellation-platform-go/streams/valkey"
)

const (
	cmdsConsumer = "+xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream +xinfo|consumers " +
		"+xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange"
	selReadIdentity = "(%R~events.stream:identity +xrange +xinfo|stream)"
)

// U22: the text of the ACL selectors with no option.
func TestU22ACLSelectors(t *testing.T) {
	want := "(~events.stream:helpdesk +xadd +xtrim)"
	if got := streamsvalkey.ACLSelectors("helpdesk"); got != want {
		t.Errorf("ACLSelectors = %q\nwant %q", got, want)
	}
}

// U25: an app name with ACL syntax is not accepted.
func TestU25InvalidApp(t *testing.T) {
	for _, app := range []string{"x) (~* +@all", "a b", "", "Helpdesk", "a:b", "*", "ident?ty", "[a-z]"} {
		for name, fn := range map[string]func(){
			"ACLSelectors":   func() { streamsvalkey.ACLSelectors(app) },
			"ConsumeStreams": func() { streamsvalkey.ConsumeStreams(app) },
			"ReadStreams":    func() { streamsvalkey.ReadStreams(app) },
			"NewPublisher":   func() { streamsvalkey.NewPublisher(nil, app) },
			"NewTrimPurger":  func() { streamsvalkey.NewTrimPurger(nil, app) },
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("%s(%q) did not panic", name, app)
					}
				}()
				fn()
			}()
		}
	}
}

// U30 to U35, U37, U38: the ACL options. U36 is in audit_acl_test.go.
func TestU30toU38ACLOptions(t *testing.T) {
	const prod = "(~events.stream:helpdesk +xadd +xtrim)"
	cases := []struct {
		id, got, want string
	}{
		{"U30", streamsvalkey.ACLSelectors("helpdesk", streamsvalkey.ReadStreams("identity")), prod + " " + selReadIdentity},
		{"U31", streamsvalkey.ACLSelectors("events", streamsvalkey.ConsumeAllStreams()),
			"(~events.stream:events +xadd +xtrim) (~events.stream:* " + cmdsConsumer + ")"},
		{"U32", streamsvalkey.ACLSelectors("billing", streamsvalkey.ConsumeStreams("identity", "helpdesk", "identity")),
			"(~events.stream:billing +xadd +xtrim) (~events.stream:helpdesk ~events.stream:identity " + cmdsConsumer + ")"},
		{"U33", streamsvalkey.ACLSelectors("billing", streamsvalkey.ConsumeStreams("identity"), streamsvalkey.ConsumeAllStreams()),
			"(~events.stream:billing +xadd +xtrim) (~events.stream:* " + cmdsConsumer + ")"},
		{"U34", streamsvalkey.ACLSelectors("billing", streamsvalkey.ConsumeStreams("identity"), streamsvalkey.ReadStreams("identity", "email")),
			"(~events.stream:billing +xadd +xtrim) (~events.stream:identity " + cmdsConsumer + ") (%R~events.stream:email +xrange +xinfo|stream)"},
		{"U35", streamsvalkey.ACLSelectors("helpdesk", streamsvalkey.ReadStreams()), prod},
		{"U35b", streamsvalkey.ACLSelectors("helpdesk", streamsvalkey.ConsumeStreams()), prod},
		{"U37", streamsvalkey.ACLSelectors("events", streamsvalkey.ConsumeAllStreams(), streamsvalkey.ReadStreams("identity")),
			"(~events.stream:events +xadd +xtrim) (~events.stream:* " + cmdsConsumer + ")"},
		{"U38", streamsvalkey.ACLSelectors("billing", streamsvalkey.ReadStreams("identity"), streamsvalkey.ConsumeStreams("helpdesk")),
			"(~events.stream:billing +xadd +xtrim) (~events.stream:helpdesk " + cmdsConsumer + ") " + selReadIdentity},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			if c.got != c.want {
				t.Errorf("got %q\nwant %q", c.got, c.want)
			}
		})
	}
}

// U39: a change to the slice after the option is made has no effect.
func TestU39SliceChangeAfterOption(t *testing.T) {
	for name, mk := range map[string]func(...string) streamsvalkey.StreamAccess{
		"ConsumeStreams": streamsvalkey.ConsumeStreams,
		"ReadStreams":    streamsvalkey.ReadStreams,
	} {
		t.Run(name, func(t *testing.T) {
			apps := []string{"identity"}
			opt := mk(apps...)
			apps[0] = "x) (~* +@all"
			got := streamsvalkey.ACLSelectors("helpdesk", opt)
			if strings.Contains(got, "@all") || !strings.Contains(got, "events.stream:identity") {
				t.Errorf("ACLSelectors = %q", got)
			}
		})
	}
}
