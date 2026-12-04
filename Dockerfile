# syntax=docker/dockerfile:1

FROM golang:1.26.11-bookworm AS build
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
