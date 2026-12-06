# tiny-ci: one binary, built from source. The UI is built with pnpm, then
# embedded into the Go binary (web/embed.go).
FROM node:22-slim AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist web/dist
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /tiny-ci ./cmd/tiny-ci

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /tiny-ci /usr/local/bin/tiny-ci
# /data holds db.sqlite3; TINY_CI_SECRET_KEY seals credentials at rest.
VOLUME /data
ENV TINY_CI_DB=/data/db.sqlite3
EXPOSE 9700
ENTRYPOINT ["tiny-ci"]
CMD ["serve", "-listen", ":9700", "-db", "/data/db.sqlite3"]
