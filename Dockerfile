# denpa-nasne-agent のビルド。Jetson Nano (arm64) でも x86_64 でも、
# ホストでそのまま docker build すればそのアーキテクチャ向けになる。
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/denpa-nasne-agent .

FROM alpine:3.20
RUN mkdir -p /config
COPY --from=build /out/denpa-nasne-agent /usr/local/bin/denpa-nasne-agent
ENV AGENT_CONFIG_DIR=/config
VOLUME /config
EXPOSE 25252
ENTRYPOINT ["/usr/local/bin/denpa-nasne-agent"]
