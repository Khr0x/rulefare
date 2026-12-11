# syntax=docker/dockerfile:1

# Build stage. T3.3 adds a Node stage for the React app; until then there is no
# web/ directory and the binary is built without embedded UI assets.
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
# Download modules before copying the sources so code changes keep this layer.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags='-s -w' -o /out/rulefare ./cmd/rulefare

# Runtime stage: distroless has no shell or curl. The binary lives in PATH so
# `docker compose exec app rulefare ...` works, and Compose probes
# `rulefare healthcheck`, which exits 0 only when /readyz returns HTTP 200.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
COPY --from=build /out/rulefare /usr/local/bin/rulefare
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/rulefare"]
CMD ["serve"]
