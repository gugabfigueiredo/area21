FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/nostrwire ./internal/nostrwire
COPY cmd/a21-zap ./cmd/a21-zap
RUN CGO_ENABLED=0 go build -o /out/a21-zap ./cmd/a21-zap

FROM alpine:3.21
RUN adduser -D -u 10001 zap
USER zap
COPY --from=build /out/a21-zap /usr/local/bin/a21-zap
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/a21-zap"]
