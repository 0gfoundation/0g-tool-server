//go:build mockexa

package main

// newUpstream of the build for tests, which can be pointed at mockexa. It has
// no root certificates, so exa.New refuses an https URL, such as the real Exa's.
// Never deploy it.
func newUpstream(getenv func(string) string) (upstream, error) {
	return upstream{
		exaURL:     or(getenv("EXA_BASE_URL"), "http://mockexa:8080"),
		listenAddr: or(getenv("LISTEN_ADDR"), ":8080"),
	}, nil
}
