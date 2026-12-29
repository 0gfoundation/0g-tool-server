module github.com/0gfoundation/0g-tool-server

go 1.26.12 // as in Dockerfile; CI tests with this version

require (
	github.com/0gfoundation/0g-pc-e2ee/protocol v0.0.0-20261225071050-53065b158a80
	github.com/decred/dcrd/dcrec/secp256k1/v4 v4.4.0
	golang.org/x/crypto v0.62.0
)

require (
	github.com/cloudflare/circl v1.6.4 // indirect
	github.com/gowebpki/jcs v1.0.2 // indirect
	golang.org/x/sys v0.51.0 // indirect
)
