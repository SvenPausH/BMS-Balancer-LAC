FROM golang:1-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bms-balancer .

FROM scratch
COPY --from=build /bms-balancer /bms-balancer
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/bms-balancer", "-data", "/data"]
