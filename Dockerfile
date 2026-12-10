# Build the manager binary
FROM golang:1.27.4 AS builder
WORKDIR /workspace

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Build
COPY main.go ./
COPY api/ api/
COPY cloud/ cloud/
COPY controllers/ controllers/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -o manager main.go

# Use distroless as minimal base image
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/manager .
USER 65532:65532

ENTRYPOINT ["/manager"]