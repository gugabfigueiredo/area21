FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/a21-waiting-shop ./internal/waitingshop/image

FROM scratch
COPY --from=build /out/a21-waiting-shop /a21-waiting-shop
USER 10001
ENTRYPOINT ["/a21-waiting-shop"]
