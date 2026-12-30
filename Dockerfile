# No "syntax=" line: it would pull a frontend image that is not pinned.
#
#   docker build --platform linux/amd64 -t tool-server .
#   docker build --platform linux/amd64 --target tool-shell -t tool-shell .
#   docker build --platform linux/amd64 --target file-parser -t file-parser .
#   docker build --platform linux/amd64 --target mockexa -t mockexa .
#   docker build --platform linux/amd64 --target tool-server-mockexa -t tool-server-mockexa .

# golang:1.26-alpine (1.26.12)
FROM --platform=$BUILDPLATFORM golang@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -buildid=" -o /out/ ./cmd/...

# tool-server for tests, which can be pointed at mockexa. A stage of its own, so
# that the production image is built without it.
FROM build AS build-mockexa
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags mockexa -trimpath -ldflags="-s -w -buildid=" -o /out-mockexa/ ./cmd/tool-server

# gcr.io/distroless/static-debian12:nonroot. It has the CA certificates that
# HTTPS needs, and no shell.
FROM gcr.io/distroless/static-debian12@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS base
USER 65532:65532

FROM base AS mockexa
EXPOSE 8080
COPY --from=build /out/mockexa /mockexa
ENTRYPOINT ["/mockexa"]

FROM base AS tool-server-mockexa
EXPOSE 8080
COPY --from=build-mockexa /out-mockexa/tool-server /tool-server
ENTRYPOINT ["/tool-server"]

FROM base AS tool-shell
EXPOSE 3080
COPY --from=build /out/shell /tool-shell
ENTRYPOINT ["/tool-shell"]

# alpine:3.25 (3.25.1). The files it parses are untrusted, so keep poppler up to
# date. Alpine drops a package once it has a newer one: the build then fails
# until the version here is raised. poppler-data is for Chinese, Japanese and
# Korean PDFs that do not map their text to Unicode themselves.
FROM alpine@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS file-parser
RUN apk add --no-cache poppler-utils=25.12.0-r1 poppler-data=0.4.12-r0
COPY --from=build /out/file-parser /file-parser
USER 65532:65532
ENTRYPOINT ["/file-parser"]

# Last, so that it is the default.
FROM base AS tool-server
EXPOSE 8080
COPY --from=build /out/tool-server /tool-server
ENTRYPOINT ["/tool-server"]
