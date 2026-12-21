# No "syntax=" line: it would pull a frontend image that is not pinned.
#
#   docker build --platform linux/amd64 -t tool-server .
#   docker build --platform linux/amd64 --target mockexa -t mockexa .

# golang:1.26-alpine (1.26.12)
FROM --platform=$BUILDPLATFORM golang@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -buildid=" -o /out/ ./cmd/...

# gcr.io/distroless/static-debian12:nonroot. It has the CA certificates that
# HTTPS needs, and no shell.
FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS base
USER 65532:65532
EXPOSE 8080

FROM base AS mockexa
COPY --from=build /out/mockexa /mockexa
ENTRYPOINT ["/mockexa"]

# Last, so that it is the default.
FROM base AS tool-server
COPY --from=build /out/tool-server /tool-server
ENTRYPOINT ["/tool-server"]
