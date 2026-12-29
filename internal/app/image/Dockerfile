FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/a21-app ./internal/app/image

FROM scratch
COPY --from=build /out/a21-app /a21-app
USER 10001
ENTRYPOINT ["/a21-app"]
