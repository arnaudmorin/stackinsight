# Build from the repository root:
#   docker build -f deploy/docker/Dockerfile -t stackinsight:local .

FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/stackinsight ./cmd/stackinsight

# Static binary, no shell, runs as uid 65532; scratch has no /tmp, hence TMPDIR.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/stackinsight /usr/local/bin/stackinsight
USER 65532:65532
ENV STACKINSIGHT_DB=/data/stackinsight.db \
    TMPDIR=/data
ENTRYPOINT ["/usr/local/bin/stackinsight"]
