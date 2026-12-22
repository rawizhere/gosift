# syntax=docker/dockerfile:1
# ---- build ----
FROM golang:1.27-alpine AS builder

RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Pure-Go sqlite, no CGO; migrations embedded
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -trimpath -o /gosift ./cmd/app

# ---- runtime ----
FROM alpine:3.25 AS runtime

RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata && \
    addgroup -S app && adduser -S app -G app && \
    mkdir -p /data && chown app:app /data

COPY --from=builder /gosift /usr/local/bin/gosift

USER app
WORKDIR /app

# SQLite file lives on the /data volume
VOLUME ["/data"]

CMD ["gosift"]
