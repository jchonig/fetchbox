FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /app
COPY src/go.mod src/go.sum ./
RUN go mod download
COPY src/ .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o fetchbox .

FROM ghcr.io/linuxserver/baseimage-alpine:3.21@sha256:9a6c7c48a3cc4b94dded2d5db15f7e080330d56e6282a5c56e77c53774823818
COPY --from=builder /app/fetchbox /usr/local/bin/fetchbox
COPY root/ /
VOLUME ["/config"]
