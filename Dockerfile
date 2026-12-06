# Build stage
FROM golang:1.26-alpine AS builder

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o spendly .

# Run stage
FROM alpine:3.20

RUN apk --no-cache add ca-certificates tzdata \
	&& addgroup -S spendly && adduser -S spendly -G spendly

WORKDIR /app

COPY --from=builder /app/spendly .

# The app writes SQLite and receipt files locally.
RUN mkdir -p uploads/receipts && chown -R spendly:spendly /app

USER spendly

ENV PORT=8080 SPENDLY_HOST=0.0.0.0
EXPOSE 8080

CMD ["./spendly"]
