FROM golang:1.27 AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM source AS test
CMD ["sh", "-c", "go vet ./... && go test -race -count=1 ./..."]

FROM source AS build
RUN CGO_ENABLED=0 go build -o /server ./cmd/server

FROM scratch AS api
COPY --from=build /server /server
USER 65532
ENTRYPOINT ["/server"]
