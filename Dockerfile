# syntax=docker/dockerfile:1
#
#   docker build --build-arg GO_VERSION="$(sed -n 's/^go //p' go.mod)" \
#     --build-arg VERSION=1.2.3 --build-arg COMMIT="$(git rev-parse HEAD)" .
#
# The Go version lives in go.mod. CI passes it as GO_VERSION; the default is a
# fallback for plain local builds, and CI fails if it differs from go.mod.
ARG GO_VERSION=1.26.11

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=unknown
RUN go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
    -o /out/partbook ./cmd/partbook

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/partbook /partbook
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/partbook"]
CMD ["serve"]
