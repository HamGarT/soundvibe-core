# Build multi-stage con imagen final alpine. Mismo patron que
# soundvibe-media/signaling/Dockerfile, para que los dos servicios Go del
# proyecto se construyan y se operen igual.
FROM golang:1.25-alpine AS builder

WORKDIR /src

# Las dependencias se copian primero para que la capa de modulos se reutilice
# mientras no cambien go.mod/go.sum.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO_ENABLED=0 para un binario estatico que corra en alpine sin glibc.
# -trimpath y -ldflags="-s -w" reducen el tamano y quitan rutas de la maquina
# de build del binario final.
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/server ./cmd/server

FROM alpine:3.20

# ca-certificates por si se agregan llamadas HTTPS salientes; tzdata para que
# los timestamps en UTC se formateen bien.
RUN apk add --no-cache ca-certificates tzdata wget \
    && addgroup -S soundvibe \
    && adduser -S -G soundvibe soundvibe

COPY --from=builder /out/server /usr/local/bin/server

USER soundvibe

EXPOSE 8091

# Se usa GET y no --spider: --spider manda HEAD, y el router responde 405 a HEAD
# en una ruta registrada como GET, con lo que el contenedor queda marcado
# unhealthy aunque el servicio funcione perfectamente.
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --quiet --tries=1 --output-document=/dev/null http://localhost:8091/health || exit 1

ENTRYPOINT ["/usr/local/bin/server"]
