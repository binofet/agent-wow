FROM golang:1.27.1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY pkg ./pkg
COPY modules/buddy-battleground ./modules/buddy-battleground
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /buddy-battleground ./modules/buddy-battleground/cmd

FROM scratch
USER 65532:65532
COPY --from=build /buddy-battleground /buddy-battleground
ENTRYPOINT ["/buddy-battleground"]
