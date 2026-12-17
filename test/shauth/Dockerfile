# Google's mirror of the exact official image avoids the public ECR quota
# that shared CI runners exhausted during security qualification.
FROM mirror.gcr.io/library/golang:1.27.5-alpine@sha256:5f45016684b61f62471a0fb44e9f5db16a4583df2cd2897c8e601123415c124d AS builder
# Re-enable toolchain auto-download (the golang image pins GOTOOLCHAIN=local) so
# the image builds with whatever toolchain go.mod requires.
ENV GOTOOLCHAIN=auto
ARG BLEEPHUB_TEST_REVISION
WORKDIR /src
COPY go.mod go.sum ./
# go.mod replaces the gitstore and gcsclient libraries with ./gitstore and
# ./gcsclient, so the module graph cannot be loaded, nor the server built,
# without them.
COPY gitstore ./gitstore
COPY gcsclient ./gcsclient
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags="-X main.version=sso-contract -X main.commit=${BLEEPHUB_TEST_REVISION} -X main.publishedAt=2026-07-21T00:00:00Z" \
      -o /bleephub ./cmd/bleephub

# Google's mirror of the exact official image avoids the public ECR quota
# that shared CI runners exhausted during security qualification.
FROM mirror.gcr.io/library/alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache ca-certificates
COPY --from=builder /bleephub /usr/local/bin/bleephub
ENTRYPOINT ["bleephub"]
