package egress_test

import (
	"fmt"
	"net/netip"

	"github.com/techorionai/constellation-platform-go/egress"
)

func ExampleCheckURL() {
	_, err := egress.CheckURL("https://10.0.0.1/hook", egress.Policy{}, false)
	fmt.Println(err)
	_, err = egress.CheckURL("https://example.com/hook", egress.Policy{}, false)
	fmt.Println(err)
	// Output:
	// egress: address refused
	// <nil>
}

func ExamplePolicy_Check() {
	p := egress.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	fmt.Println(p.Check(netip.MustParseAddr("127.0.0.1")))
	fmt.Println(p.Check(netip.MustParseAddr("169.254.169.254")))
	// Output:
	// <nil>
	// egress: address refused
}
