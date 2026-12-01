FROM golang:1.27.3@sha256:e519d3b0a5b285e5aa53ab9eef02bc6bbb9cb04608389b743a136a9ce75f0d1e AS builder

ARG VERSION=main
ARG COMMIT_SHA=none
ARG BUILD_TIME=unknown

WORKDIR /go/src

COPY . .

RUN go build -ldflags "-s -w \
    -X 'main.Version=${VERSION}' \
    -X 'main.CommitSHA=${COMMIT_SHA}' \
    -X 'main.BuildTime=${BUILD_TIME}'" \
    -o minecraft-bedrock-broadcast-relay ./cmd/minecraft-bedrock-broadcast-relay

FROM gcr.io/distroless/base-debian13:nonroot@sha256:7088bf1cdc94a65af4e0d5ad94518ed489a372dec1ece38ff4411c6c15fb5864

COPY --from=builder /go/src/minecraft-bedrock-broadcast-relay /minecraft-bedrock-broadcast-relay

EXPOSE 7551/udp

ENTRYPOINT ["/minecraft-bedrock-broadcast-relay"]