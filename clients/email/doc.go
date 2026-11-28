// Package email is the client of the email service API.
//
// The file email.gen.go comes from the OpenAPI file in api/openapi. Do not
// change it by hand. The tag of the contracts release is in
// api/openapi/CONTRACTS_VERSION. To update the client, copy the OpenAPI file of a
// new release, write the tag in CONTRACTS_VERSION, and run go generate ./... in
// the module. CI fails if the generated file is not current.
//
// [New] makes a [ClientWithResponses] that adds a bearer token for the audience
// "email" to each request. The caller gives the token source and the scopes. A
// sender asks for email:message:send. The package imports the port
// auth.TokenSource, not the adapter auth/clientcred.
//
// The generated methods return no error for a 4xx or a 5xx result. Use
// [ResponseError] with the HTTP response and the body to get an error. Use
// [RequestError] for the error of a call. Use [errors.Is] with the errors of
// this package, and [RetryAfter] for the wait time.
//
// A caller sets an Idempotency-Key header on a send. A retry of the same
// message uses the same key.
//
// The client has no setting for the email provider. The provider is a setting
// of the email service.
//
// Config is read with envPrefix:"EMAIL__":
//
//	EMAIL__URL      base URL of the email service, required
//	EMAIL__TIMEOUT  time limit of one request, default 10s
//	EMAIL__ALLOW_INSECURE_HTTP
//	                allows the scheme http for the URL, default false
package email
