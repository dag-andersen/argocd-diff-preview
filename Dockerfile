# Build stage
FROM golang:1-bookworm AS build

# https://docs.docker.com/reference/dockerfile/#automatic-platform-args-in-the-global-scope
ARG TARGETARCH

# create a new empty shell project
WORKDIR /argocd-diff-preview

# Copy go mod and sum files
COPY go.mod go.sum ./

# Download dependencies (base cache)
RUN go mod download

# Install kind and Argo CD (these are stable and should be cached)
RUN apt-get update && apt-get install -y curl
RUN curl -Lo ./kind https://kind.sigs.k8s.io/dl/v0.31.0/kind-linux-${TARGETARCH} && \
    chmod +x ./kind

# Copy source code - only what's needed
COPY cmd/ ./cmd/
COPY pkg/ ./pkg/
COPY argocd-config/ ./argocd-config/

# Build arguments for version information (declared late to maximize cache hits)
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown

# Build the application with version information
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags="-s -w -X 'main.Version=${VERSION}' -X 'main.Commit=${COMMIT}' -X 'main.BuildDate=${BUILD_DATE}'" \
    -trimpath \
    -o argocd-diff-preview ./cmd

FROM gcr.io/distroless/static-debian12 AS final

# OCI labels - lets tools like Renovate link the image to the source repository and changelog
LABEL org.opencontainers.image.source="https://github.com/dag-andersen/argocd-diff-preview" \
      org.opencontainers.image.url="https://github.com/dag-andersen/argocd-diff-preview" \
      org.opencontainers.image.documentation="https://dag-andersen.github.io/argocd-diff-preview/" \
      org.opencontainers.image.title="argocd-diff-preview" \
      org.opencontainers.image.description="Render and diff Argo CD applications between branches" \
      org.opencontainers.image.licenses="Apache-2.0"

# Copy necessary binaries from the build stage
COPY --from=build /argocd-diff-preview/kind /usr/local/bin/kind
COPY --from=build /argocd-diff-preview/argocd-diff-preview .

# Copy docker from the docker image
COPY --from=docker:dind /usr/local/bin/docker /usr/local/bin/

# copy argocd helm chart values
COPY ./argocd-config/*.yaml ./argocd-config/

ENV IN_CONTAINER="true"

# Build-specific labels (declared late to maximize cache hits)
ARG VERSION=dev
ARG COMMIT=unknown
ARG REVISION=${COMMIT}
ARG BUILD_DATE=unknown
LABEL org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.created="${BUILD_DATE}"

# set the startup command to run your binary
ENTRYPOINT ["./argocd-diff-preview"]
