# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS builder

WORKDIR /src
RUN apk add --no-cache ca-certificates

COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

ARG VERSION=0.1.0
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath \
    -ldflags="-s -w -X main.Version=${VERSION}" \
    -o /out/routevcr ./cmd/routevcr

FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /out/routevcr /routevcr

EXPOSE 8080
USER 65532:65532

ENTRYPOINT ["/routevcr"]
CMD ["serve", "-listen", ":8080"]
