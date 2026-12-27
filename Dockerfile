FROM docker.io/library/golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/rss-aggregator . && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/rss-aggregator /rss-aggregator
COPY --from=build --chown=nonroot:nonroot /out/data /data
ENV RSS_ADDR=:8080 RSS_DB=/data/rss.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/rss-aggregator"]
