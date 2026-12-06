# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build

ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
ARG TARGETVARIANT

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN set -eux; \
    export GOOS="${TARGETOS:-linux}"; \
    if [ -n "${TARGETARCH}" ]; then export GOARCH="${TARGETARCH}"; fi; \
    if [ -n "${TARGETVARIANT}" ]; then export GOARM="${TARGETVARIANT#v}"; fi; \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/xhttp-node ./cmd/xhttp-node

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/xhttp-node /usr/local/bin/xhttp-node
USER nonroot:nonroot
EXPOSE 80 443 8080
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/xhttp-node"]
