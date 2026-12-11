FROM golang:1.23-alpine AS builder
WORKDIR /src
COPY go.mod *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /live-allinone .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=builder /live-allinone /app/live-allinone
EXPOSE 35455
CMD ["/app/live-allinone"]
