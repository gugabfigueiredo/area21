FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/a21-hostile-relay ./internal/hostile/image

FROM scratch
COPY --from=build /out/a21-hostile-relay /a21-hostile-relay
USER 10001
EXPOSE 7777
ENTRYPOINT ["/a21-hostile-relay"]
