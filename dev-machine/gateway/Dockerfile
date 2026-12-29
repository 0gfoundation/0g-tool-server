# Test image of the gateway: static binaries with CA certificates, for Intel's
# collateral service; no shell. The new build's image also holds mockupstream
# and gwcompare from the same commit.
FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
USER 65532:65532
COPY bin/ /usr/bin/
ENTRYPOINT ["/usr/bin/gateway"]
