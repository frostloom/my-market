# Builds the Go benchmark adapter from the repository root so it shares the
# product's go.mod and go.sum. It is not a product image and runs nothing from
# the commerce code.
FROM docker.m.daocloud.io/library/golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY benchmarks/polyglot/gen ./benchmarks/polyglot/gen
COPY benchmarks/polyglot/go ./benchmarks/polyglot/go
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./benchmarks/polyglot/go/cmd/server

FROM docker.m.daocloud.io/library/alpine:3.20
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/server /usr/local/bin/server
EXPOSE 9090
ENTRYPOINT ["/usr/local/bin/server"]
