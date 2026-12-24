FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/a21-scan ./internal/scan/image

FROM scratch
COPY --from=build /out/a21-scan /a21-scan
USER 10001
ENTRYPOINT ["/a21-scan"]
