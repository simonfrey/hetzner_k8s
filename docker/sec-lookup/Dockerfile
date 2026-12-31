# Lookup of CVE, CWE, CAPEC, ATT&CK and Sigma for Open WebUI. One static Go
# binary without state. See README.md.
FROM golang:1.27.5-alpine AS build
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && go test ./... && go build -trimpath -ldflags "-s -w" -o /out/sec-lookup .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/sec-lookup /sec-lookup
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/sec-lookup"]
