FROM golang:1.26-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/nora ./cmd/nora

# ---------------------------------------------------------------------------
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata

COPY --from=builder /bin/nora /bin/nora
COPY --from=builder /app/config /app/config

EXPOSE 9090

ENTRYPOINT ["/bin/nora"]
