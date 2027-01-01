FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS builder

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

FROM gcr.io/distroless/base-debian13:nonroot@sha256:90ec1ffea069bc956aefca8e868eaf22db7126950e25fc63913c07a5c518ec75

COPY --from=builder /go/src/minecraft-bedrock-broadcast-relay /minecraft-bedrock-broadcast-relay

EXPOSE 7551/udp

ENTRYPOINT ["/minecraft-bedrock-broadcast-relay"]