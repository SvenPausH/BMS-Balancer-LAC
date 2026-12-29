# Gebaut wird auf der Architektur des Rechners, Go übersetzt für die Zielplattform.
FROM --platform=$BUILDPLATFORM golang:1-alpine AS build
ARG TARGETOS TARGETARCH TARGETVARIANT
WORKDIR /src
COPY server/ .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w" -o /bms-balancer .
RUN cp /usr/local/go/LICENSE /Go-LICENSE

FROM scratch
LABEL org.opencontainers.image.title="BMS-Balancer-LAC" \
      org.opencontainers.image.description="BMS und Neey-Balancer auslesen und einstellen" \
      org.opencontainers.image.licenses="GPL-3.0-only"
# Ohne die Zertifikate scheitert TLS zu InfluxDB und MQTT mit öffentlichem Zertifikat.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY LICENSE LIZENZEN.md /
COPY lizenzen /lizenzen
COPY --from=build /Go-LICENSE /lizenzen/Go-LICENSE.txt
COPY --from=build /bms-balancer /bms-balancer
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/bms-balancer", "-data", "/data"]
