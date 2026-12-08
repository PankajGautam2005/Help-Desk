# ---- build ----
FROM golang:1.26-alpine AS build
WORKDIR /src

# Cache module downloads separately from source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# SQL migrations are embedded into the binary (see migrations/embed.go).
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/helpdesk-api ./cmd/api

# ---- run ----
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata wget \
    && addgroup -S app && adduser -S -G app app
COPY --from=build /out/helpdesk-api /usr/local/bin/helpdesk-api

USER app
EXPOSE 8080
ENV APP_ENV=production
ENTRYPOINT ["/usr/local/bin/helpdesk-api"]
