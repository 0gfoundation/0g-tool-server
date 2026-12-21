# Test image of the broker: the static binary only. The release image
# (api/Dockerfile + `make oci`) adds Python for NVIDIA attestation, which a
# machine without a GPU does not use.
FROM alpine:3.22
COPY broker /usr/bin/broker
WORKDIR /app
ENTRYPOINT ["/usr/bin/broker"]
