FROM golang:1.26.12-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/notes . && mkdir -p /out/data

FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /out/notes /notes
COPY --from=builder --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8090
ENTRYPOINT ["/notes", "--dir", "/data", "serve", "--http=0.0.0.0:8090"]
