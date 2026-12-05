FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /golang-sis-project .

FROM alpine:3
WORKDIR /app
COPY --from=build /golang-sis-project ./golang-sis-project
COPY web ./web
USER nobody
EXPOSE 8080
ENTRYPOINT ["./golang-sis-project"]
CMD ["-addr", ":8080"]
