FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
WORKDIR /src
ENV GOTOOLCHAIN=local
COPY backend/go.mod backend/go.sum ./
RUN go mod download && go mod verify
COPY backend/internal ./internal
COPY backend/cmd ./cmd
COPY docs/contracts/openapi.json /app/openapi.json
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /app/afr ./cmd/afr

RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /bin-runner ./cmd/runner

FROM scratch AS runner
COPY --from=build /bin-runner /runner

FROM scratch AS runtime
COPY --from=build /app /app
USER 10001:10001
ENTRYPOINT ["/app/afr"]
CMD ["api"]
