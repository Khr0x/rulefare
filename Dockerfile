# syntax=docker/dockerfile:1

# Build stage. T3.3 adds a Node stage for the React app; until then there is no
# web/ directory and the binary is built without embedded UI assets.
FROM golang:1.27.1-bookworm@sha256:8d48e12ec56735e9358640898b9d9b9fcca110612ed8a5567438c0a1baa24e66 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
# Download modules before copying the sources so code changes keep this layer.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags='-s -w' -o /out/rulefare ./cmd/rulefare

# Runtime stage: distroless has no shell or curl. Compose probes
# `rulefare healthcheck`, which exits 0 only when /readyz returns HTTP 200.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
COPY --from=build /out/rulefare /rulefare
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/rulefare"]
CMD ["serve"]
