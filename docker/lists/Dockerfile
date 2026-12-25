# Lists (https://list.tools.simon-frey.com): keyboard-driven outliner with a
# Checkvist-compatible API. One static Go binary, web page included. See README.md.
FROM golang:1.27.5-alpine AS build
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && go test ./... && go build -trimpath -ldflags "-s -w" -o /out/lists .
RUN mkdir /out/data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/lists /lists
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/lists"]
CMD ["serve"]
