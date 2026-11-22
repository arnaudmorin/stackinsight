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

# Static binary, no shell, runs as uid 65532 ("nonroot").
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/stackinsight /usr/local/bin/stackinsight
ENV STACKINSIGHT_DB=/data/stackinsight.db
ENTRYPOINT ["/usr/local/bin/stackinsight"]
