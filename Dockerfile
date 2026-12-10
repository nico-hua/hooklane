FROM golang:1.27.4-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY api/ ./api/
COPY database/ ./database/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/hooklane-api ./cmd

FROM alpine:3.23
COPY --from=build /out/hooklane-api /usr/local/bin/hooklane-api
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/hooklane-api"]
