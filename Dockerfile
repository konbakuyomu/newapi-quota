# The quota service as one static binary. Build from the repository root: docker build -t newapi-quota .
# GO_IMAGE can name the same image on a registry mirror.
ARG GO_IMAGE=golang:1.25-alpine
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /newapi-quota ./cmd/newapi-quota

FROM scratch
# Root certificates, for a NEWAPI_URL that is https.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /newapi-quota /newapi-quota
USER 65534:65534
EXPOSE 8080 8081
ENTRYPOINT ["/newapi-quota"]
