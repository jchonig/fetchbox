FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /app
COPY src/go.mod src/go.sum ./
RUN go mod download
COPY src/ .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o fetchbox .

FROM ghcr.io/linuxserver/baseimage-alpine:3.25@sha256:75fb495be405060eed0ce213616ed584540ccef08d3f386e48720b8c9a1a1ded
COPY --from=builder /app/fetchbox /usr/local/bin/fetchbox
COPY root/ /
VOLUME ["/config"]
