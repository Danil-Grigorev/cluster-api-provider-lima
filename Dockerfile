# Build the manager binary (the agent is the `agent` subcommand of it)
FROM golang:1.27.5 AS builder
WORKDIR /workspace

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Build
COPY *.go ./
COPY scripts/ scripts/
COPY templates/ templates/
COPY api/ api/
COPY cloud/ cloud/
COPY controllers/ controllers/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -o manager .

# Use distroless as minimal base image
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/manager .
USER 65532:65532
ENTRYPOINT ["/manager"]
