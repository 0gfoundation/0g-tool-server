module github.com/0gfoundation/0g-tool-server/dev-machine/client

go 1.27.0

require (
	github.com/0gfoundation/0g-pc-e2ee/client v0.0.0
	github.com/0gfoundation/0g-tool-server v0.0.0
	github.com/0gfoundation/0g-pc-e2ee/protocol v0.0.0
	github.com/decred/dcrd/dcrec/secp256k1/v4 v4.4.0
	golang.org/x/crypto v0.60.0
)

require (
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cloudflare/circl v1.6.4 // indirect
	github.com/google/go-tdx-guest v0.3.2-0.20260730200302-2108462acb71 // indirect
	github.com/google/logger v1.1.1 // indirect
	github.com/gowebpki/jcs v1.0.1 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.72.1 // indirect
	github.com/prometheus/procfs v0.22.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

// The protocol is exported by ../build.sh. The tool server is only here for the
// PDFs of its tests; the module path above is what allows using them.
replace (
	github.com/0gfoundation/0g-tool-server => ../..
	github.com/0gfoundation/0g-pc-e2ee/client => ../.build/pc/client
	github.com/0gfoundation/0g-pc-e2ee/protocol => ../.build/pc/protocol
)
