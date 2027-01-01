# The web demo: the gateway, and the DuraKV server that it starts.

# Go can build for another processor, so this step always runs at full speed.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...
RUN mkdir /data

# Nothing but the two programs: no shell, no packages to keep up to date.
FROM scratch
LABEL org.opencontainers.image.source=https://github.com/Harsh-up3131/durakv
COPY --from=build /out/ /
# A new volume takes over the owner of this folder.
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/durakv-gateway", "--addr", ":8080", "--dir", "/data"]
