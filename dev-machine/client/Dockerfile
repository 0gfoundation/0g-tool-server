# Static binary with CA certificates for Intel's collateral service; no shell.
FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
USER 65532:65532
COPY client /client
ENTRYPOINT ["/client"]
