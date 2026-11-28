package integration_test

import (
	"testing"

	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
)

// U1: the generated names of the identity and events clients from the contract
// v0.12.0. The check is here because the lint rule for clients/email denies
// imports of other adapters in that package.
func TestU1IdentityAndEventsNames(t *testing.T) {
	// The code compiles only if the generated names exist.
	_ = (*identity.ClientWithResponses).MeMfaGetWithResponse
	_ = (*events.ClientWithResponses).EventTypesListWithResponse
	_ = (*events.ClientWithResponses).EventTypeRegistrationsRegisterWithResponse
}
