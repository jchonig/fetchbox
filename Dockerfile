FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /app
COPY src/go.mod src/go.sum ./
RUN go mod download
COPY src/ .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o fetchbox .

FROM ghcr.io/linuxserver/baseimage-alpine:3.25@sha256:183f330711b9265b94394562317df6b0cf33a676277fce85c5e1b4d7d2a7c4ab
COPY --from=builder /app/fetchbox /usr/local/bin/fetchbox
COPY root/ /
VOLUME ["/config"]
