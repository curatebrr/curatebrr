FROM node:24-alpine AS frontend
RUN npm install --global corepack@0.34.6 && corepack enable
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.27-alpine AS backend
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /src/web/dist ./web/dist
ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_DATE=unknown
RUN go build -trimpath -ldflags "-s -w -X github.com/curatebrr/curatebrr/internal/buildinfo.Version=${VERSION} -X github.com/curatebrr/curatebrr/internal/buildinfo.Commit=${GIT_COMMIT} -X github.com/curatebrr/curatebrr/internal/buildinfo.Date=${BUILD_DATE}" -o /out/curatebrr ./cmd/curatebrr

FROM alpine:3.23
LABEL org.opencontainers.image.source="https://github.com/curatebrr/curatebrr"
ENV XDG_CONFIG_HOME=/config \
    CURATEBRR__HOST=0.0.0.0
WORKDIR /config
COPY --from=backend /out/curatebrr /usr/local/bin/curatebrr
VOLUME /config
EXPOSE 7477
HEALTHCHECK CMD ["/usr/local/bin/curatebrr", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/curatebrr"]
CMD ["serve"]
