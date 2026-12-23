FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/a21-bridge ./internal/bridge/image

FROM scratch
COPY --from=build /out/a21-bridge /a21-bridge
USER 10001
EXPOSE 7777
ENTRYPOINT ["/a21-bridge"]
