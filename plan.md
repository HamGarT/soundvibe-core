# Plan de construcción — SoundVibe Core Backend (usuarios, amigos, permisos)

## Contexto para Claude Code

Este backend es **independiente de Combiyki** (otro proyecto del mismo autor,
Spring Boot + Postgres, no tocar ni reutilizar). Vive en su propio stack
Docker, en el mismo VPS (Contabo, 4 vCPU / 8GB RAM / 150GB disco / puerto
200 Mbit/s), junto al stack de media (`soundvibe-media`: LiveKit SFU +
servicio de señalización en Go, ya construido aparte).

**Objetivo de este servicio:** gestionar usuarios, autenticación, relaciones
de amistad, y permisos de quién puede ver/escuchar la actividad de música de
quién. NO maneja el audio en sí (eso lo hace LiveKit) ni la señalización de
rooms (eso lo hace el servicio `signaling` de `soundvibe-media`) — este
backend solo responde preguntas de "¿quién es este usuario?" y "¿puede X ver
la actividad de Y?".

Este servicio será consultado internamente por el servicio `signaling` de
`soundvibe-media` vía HTTP (endpoint `/internal/listening-permission`) para
validar si un usuario puede unirse al room de otro.

## Stack técnico

- **Lenguaje:** Go 1.22+
- **Router/HTTP:** `net/http` estándar + `chi` (router ligero, sin
  dependencias pesadas) — evitar frameworks grandes tipo Gin si no aportan
  valor real
- **Base de datos:** PostgreSQL 16, contenedor propio, **separado del
  Postgres de Combiyki** (ni mismo contenedor ni mismo volumen)
- **Migraciones:** `golang-migrate/migrate`
- **Auth:** JWT propio (access token corto + refresh token), passwords con
  `bcrypt` (costo 12)
- **ORM/query:** `sqlc` para generar código type-safe desde SQL plano
  (preferible a un ORM completo — mantiene el control sobre las queries,
  bajo overhead)
- **Validación:** `go-playground/validator`
- **Testing:** `testing` estándar + `testcontainers-go` para tests de
  integración contra Postgres real

## Estructura de carpetas objetivo

```
soundvibe-core/
├── cmd/
│   └── server/
│       └── main.go
├── internal/
│   ├── config/          # carga de env vars
│   ├── db/
│   │   ├── migrations/  # archivos .sql de golang-migrate
│   │   └── sqlc/        # queries.sql + código generado por sqlc
│   ├── auth/            # JWT, bcrypt, middleware de autenticación
│   ├── users/            # handlers, service, repository de usuarios
│   ├── friendships/      # handlers, service, repository de amistades
│   ├── permissions/      # lógica de listening_share_permissions
│   └── httpserver/       # router, middlewares comunes, health check
├── go.mod
├── go.sum
├── Dockerfile
├── sqlc.yaml
└── .env.example
```

## Esquema de base de datos (migraciones iniciales)

### Migración 001: users

```sql
CREATE EXTENSION IF NOT EXISTS "pgcrypto";

CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    username VARCHAR(50) UNIQUE NOT NULL,
    email VARCHAR(255) UNIQUE NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    display_name VARCHAR(100),
    avatar_url TEXT,
    share_default VARCHAR(20) NOT NULL DEFAULT 'all_friends'
        CHECK (share_default IN ('all_friends', 'nobody', 'selected_only')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_users_username ON users(username);
CREATE INDEX idx_users_email ON users(email);
```

### Migración 002: friendships

```sql
CREATE TABLE friendships (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    requester_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    addressee_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'accepted', 'blocked')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    responded_at TIMESTAMPTZ,
    UNIQUE (requester_id, addressee_id),
    CHECK (requester_id != addressee_id)
);

CREATE INDEX idx_friendships_requester ON friendships(requester_id);
CREATE INDEX idx_friendships_addressee ON friendships(addressee_id);
CREATE INDEX idx_friendships_status ON friendships(status);
```

### Migración 003: listening_share_exceptions

```sql
CREATE TABLE listening_share_exceptions (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    friend_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    excluded BOOLEAN NOT NULL,
    -- true  = excluir a friend_id cuando share_default = 'all_friends'
    -- false = incluir a friend_id cuando share_default = 'selected_only'
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, friend_id)
);
```

### Migración 004: refresh_tokens

```sql
CREATE TABLE refresh_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash VARCHAR(255) NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_refresh_tokens_user ON refresh_tokens(user_id);
```

## Endpoints a implementar (por fases)

### Fase 1 — Auth y usuarios (base indispensable)

| Método | Ruta | Auth | Descripción |
|---|---|---|---|
| POST | `/auth/register` | No | Crea usuario (username, email, password) |
| POST | `/auth/login` | No | Devuelve access + refresh token |
| POST | `/auth/refresh` | No (usa refresh token) | Renueva access token |
| POST | `/auth/logout` | Sí | Revoca refresh token |
| GET | `/users/me` | Sí | Perfil del usuario autenticado |
| PATCH | `/users/me` | Sí | Editar display_name, avatar_url, share_default |
| GET | `/users/{username}` | Sí | Perfil público de otro usuario (búsqueda) |

### Fase 2 — Amistades

| Método | Ruta | Auth | Descripción |
|---|---|---|---|
| POST | `/friendships/requests` | Sí | Enviar solicitud de amistad (`addressee_id`) |
| POST | `/friendships/{id}/accept` | Sí | Aceptar solicitud |
| POST | `/friendships/{id}/reject` | Sí | Rechazar/cancelar solicitud |
| DELETE | `/friendships/{id}` | Sí | Eliminar amistad existente |
| GET | `/friendships` | Sí | Listar amigos aceptados del usuario actual |
| GET | `/friendships/requests/pending` | Sí | Solicitudes pendientes recibidas |

### Fase 3 — Permisos de compartir

| Método | Ruta | Auth | Descripción |
|---|---|---|---|
| GET | `/permissions/exceptions` | Sí | Listar excepciones actuales del usuario |
| PUT | `/permissions/exceptions/{friend_id}` | Sí | Crear/actualizar excepción (excluir o incluir) |
| DELETE | `/permissions/exceptions/{friend_id}` | Sí | Quitar excepción (vuelve al default) |

### Fase 4 — Endpoint interno (consumido por `soundvibe-media/signaling`)

| Método | Ruta | Auth | Descripción |
|---|---|---|---|
| GET | `/internal/listening-permission?host={id}&listener={id}` | API key interna (header, no JWT de usuario) | Devuelve 200 si `listener` puede escuchar a `host`, 403 si no |

**Lógica de este endpoint:**
1. Verificar que `host` y `listener` son amigos con `status = 'accepted'` — si no, 403 directo.
2. Leer `share_default` de `host`.
3. Si `all_friends`: permitir salvo que exista excepción `excluded=true` para ese `friend_id`.
4. Si `nobody`: denegar siempre.
5. Si `selected_only`: permitir solo si existe excepción `excluded=false` para ese `friend_id`.

Este endpoint debe protegerse con un **API key compartida** entre este
servicio y `soundvibe-media/signaling` (variable de entorno
`INTERNAL_API_KEY`), no con JWT de usuario — es comunicación
servicio-a-servicio, no de un cliente final.

## Docker Compose (agregar a `soundvibe-media/docker-compose.yml` o crear
uno nuevo `soundvibe-core/docker-compose.yml` — decidir según se prefiera
todo junto o separado; recomendado separado, ya que son dominios distintos
aunque compartan VPS)

```yaml
services:
  core-db:
    image: postgres:16-alpine
    container_name: sv-core-db
    restart: unless-stopped
    environment:
      POSTGRES_DB: soundvibe_core
      POSTGRES_USER: soundvibe
      POSTGRES_PASSWORD: ${CORE_DB_PASSWORD}
    volumes:
      - core-db-data:/var/lib/postgresql/data
    networks:
      - soundvibe-core-net
    deploy:
      resources:
        limits:
          cpus: "1.0"
          memory: 512M

  core-api:
    build:
      context: ./soundvibe-core
      dockerfile: Dockerfile
    container_name: sv-core-api
    restart: unless-stopped
    env_file:
      - .env
    ports:
      - "8091:8091"
    depends_on:
      - core-db
    networks:
      - soundvibe-core-net
    deploy:
      resources:
        limits:
          cpus: "0.5"
          memory: 128M

networks:
  soundvibe-core-net:
    driver: bridge

volumes:
  core-db-data:
```

## Reglas de implementación (para Claude Code)

1. **No usar Firebase para nada** — ya se descartó explícitamente por riesgo
   de costo impredecible. Todo el estado vive en Postgres propio.
2. **No tocar ni referenciar el proyecto Combiyki** (Spring Boot) — bases de
   datos y servicios completamente separados, aunque compartan VPS.
3. **JWT propio**: access token de vida corta (15 min), refresh token de
   vida larga (30 días) guardado hasheado en `refresh_tokens`, con endpoint
   de revocación.
4. **Passwords:** nunca en texto plano ni siquiera en logs; `bcrypt` costo
   12 mínimo.
5. **Migraciones versionadas** desde el día uno con `golang-migrate` — no
   auto-migrar con un ORM al arrancar.
6. **sqlc** para todas las queries — evitar SQL armado con concatenación de
   strings.
7. **Health check** en `/health` sin auth, para monitoreo/docker healthcheck.
8. **Rate limiting básico** en `/auth/login` y `/auth/register` (por IP) para
   evitar fuerza bruta — puede ser en memoria por ahora (no crítico para el
   volumen actual del proyecto).
9. **CORS**: configurar para aceptar solo el origen del cliente (app móvil
   Kotlin Multiplatform no necesita CORS real, pero si hay un panel web
   admin más adelante, sí).
10. Todos los timestamps en UTC (`TIMESTAMPTZ`), nunca `TIMESTAMP` sin zona.
11. Contenedor final del `Dockerfile` debe ser build multi-stage con imagen
    final `alpine`, igual que se hizo en `soundvibe-media/signaling/Dockerfile`
    (mismo patrón, mantener consistencia entre ambos servicios Go).

## Orden sugerido de construcción

1. Setup del proyecto: `go.mod`, estructura de carpetas, `Dockerfile`,
   `docker-compose` con Postgres levantando y healthcheck respondiendo.
2. Migraciones (las 4 de arriba) + `sqlc` generando código desde queries
   básicas de `users`.
3. Fase 1 completa (auth + perfil) con tests de integración contra Postgres
   real vía `testcontainers-go`.
4. Fase 2 (amistades) con tests.
5. Fase 3 (permisos) con tests.
6. Fase 4 (endpoint interno) — una vez listo, volver a
   `soundvibe-media/signaling/main.go` y reemplazar el placeholder de
   `checkListenPermission` para que apunte a este endpoint real en vez del
   modo abierto de desarrollo.
7. Documentar en `README.md` del proyecto cómo levantar todo junto
   (`soundvibe-media` + `soundvibe-core`) para pruebas end-to-end locales.

## Variables de entorno esperadas (`.env.example` a crear)

```
CORE_DB_HOST=core-db
CORE_DB_PORT=5432
CORE_DB_NAME=soundvibe_core
CORE_DB_USER=soundvibe
CORE_DB_PASSWORD=cambia-esto

JWT_ACCESS_SECRET=cambia-esto-tambien
JWT_REFRESH_SECRET=y-esto
JWT_ACCESS_TTL_MINUTES=15
JWT_REFRESH_TTL_DAYS=30

INTERNAL_API_KEY=clave-compartida-con-soundvibe-media-signaling

PORT=8091
```

## Fuera de alcance para este backend (no implementar aquí)

- Nada de audio/WebRTC/LiveKit — eso vive en `soundvibe-media`.
- Nada de Combiyki — proyecto totalmente distinto.
- Push notifications — se evaluará más adelante, probablemente con Firebase
  Cloud Messaging (gratis, sin el riesgo de costo de Firestore), pero no es
  parte de esta fase.

---

# Fase 5 — Capa de presencia y "tune in" (EN CURSO)

Estado al 2026-08-12: las fases 1 a 4 están terminadas y verificadas, más la
revocación en vivo (que no estaba en el plan original). De la fase 5 está hecho
el **punto 4** (permisos en lote), que era la única parte que vive en este
repo — el resto es `soundvibe-media/signaling` y el cliente KMP. Lo que sigue
son las decisiones ya tomadas para esta fase, anotadas para no rediscutirlas.

## El feature

Una pantalla de amigos donde el usuario ve **cuáles de sus amigos están activos y
qué están reproduciendo en este momento**, con un botón **"tune in"** para
sumarse a escuchar. Solo aparecen los amigos que dieron permiso — lo que ya
resuelven `share_default` y las excepciones.

## Decisiones tomadas (con el motivo, para no repetir la discusión)

**1. La room se crea cuando el host publica, NO cuando el oyente toca tune in.**
El host es el que publica audio; si el oyente entrara primero, caería en una room
vacía y escucharía silencio. LiveKit crea la room al entrar el primer
participante (`auto_create: true`).

**2. El host NO publica de forma continua: publica bajo demanda.**
Un host publicando sin oyentes cuesta poco al servidor (~13 Mbit/s con 100 hosts)
pero **le cuesta batería y datos móviles al teléfono**, para que nadie escuche.
Eso es lo que hace que una app se desinstale. Entonces: la presencia viaja por un
canal liviano, y el audio arranca recién cuando alguien toca tune in.

Lo que se compra con eso: **tune in deja de ser instantáneo** (~1-3s mientras el
host se conecta y empieza a publicar). Se disimula en la UI con "conectando…".

**3. Por lo anterior, la presencia NO puede salir de `ListRooms` de LiveKit.**
Fue una idea descartada: con publicación bajo demanda no hay ninguna room abierta
mientras la gente escucha sola, así que todos aparecerían como inactivos. La
fuente de verdad de "quién está activo y qué suena" es la capa de WebSocket.

**4. La metadata pasa por el MISMO filtro de permisos que el audio.**
Si la pantalla de amigos muestra "Ana está escuchando X" a alguien que Ana
excluyó, se filtró su actividad por la UI mientras se bloqueaba cuidadosamente su
audio. El endpoint de amigos activos va detrás de `CanListen`, no por un camino
de "presencia" separado que se olvide de preguntar.

**5. El audio sale del reproductor propio de la app, no del micrófono ni de otras
apps. NUNCA el micrófono — esto no se negocia, ni siquiera técnicamente.**

Decisión reafirmada el 2026-08-12 y cerrada: aunque el micrófono se abra y sus
datos se descarten y reemplacen por la canción (sin grabar ni enviar nada del
ambiente), **Android muestra el indicador de "micrófono en uso" mientras se
transmite**. El usuario ve que su app de música está usando el micrófono y no
razona sobre la implementación: concluye que la app lo está espiando. Eso solo
basta para hundir el producto, así que el camino soportado por el SDK de LiveKit
(sobrescribir el buffer del track de micrófono, que es lo que hace su propio
ejemplo `screenshare-audio`) **queda descartado de forma permanente**. No volver
a proponerlo.

Consecuencia técnica, verificada contra el SDK: `AudioDeviceModule` es una
envoltura fina sobre un `webrtc::AudioDeviceModule` de C++ y
`getNativeAudioDeviceModulePointer()` tiene que devolver un puntero nativo real,
así que **no se puede escribir un ADM propio en Kotlin**; y
`JavaAudioDeviceModule` siempre crea un `WebRtcAudioRecord`, sin opción de
desactivar la grabación. Es decir: sin micrófono, el audio no puede salir por el
stack WebRTC del teléfono sin código nativo. Las dos salidas que quedan son
LiveKit Ingress (RTMP, el teléfono codifica y empuja) o un ADM nativo en C++.

Los usuarios tienen los archivos **locales** en el teléfono. Esto importa porque:
- Capturar audio de otras apps (Spotify) es imposible en la práctica:
  `AudioPlaybackCapture` de Android permite que la app se niegue (y las de música
  se niegan), y en iOS no existe API. No aplica a este caso.
- Se toma el PCM del propio decodificador, antes del parlante: sin ruido de
  ambiente y sin AEC/NS/AGC arruinando la música.
- **Nunca capturar por micrófono.** Suena horrible y pide un permiso que en una
  app de música parece espionaje. Verificar que el módulo de audio de WebRTC no
  inicialice el mic igual.

**6. Se descarta la arquitectura de "copias sincronizadas".** Reproducir la copia
local de cada uno sincronizada sería casi gratis, pero los archivos son locales y
distintos por usuario: es improbable que el amigo tenga el mismo archivo. El
streaming en vivo por el SFU es la decisión correcta acá, no un lujo.
(Optimización para mucho después: si el oyente resulta tener la misma canción,
usar su copia. Agrega emparejamiento de tracks y control de deriva; no ahora.)

**7. Calidad de audio: Opus 128-192 kbps estéreo.** La calidad la decide
enteramente el cliente que publica — el SFU no transcodifica, así que en el
servidor no hay nada que tocar. En el cliente: `echoCancellation`,
`noiseSuppression`, `autoGainControl` y `dtx` en **false**; `red` en true;
`stereo` en true. Con la config por defecto (optimizada para voz, ~32 kbps mono)
la música suena a llamada telefónica.

## A construir

### Backend — `soundvibe-media/signaling`

1. **WebSocket de presencia.** El host anuncia "estoy activo, suena esto"
   (título, artista, arte, duración, posición). Autenticado con el access token
   de core vía `/internal/introspect`, igual que `/rooms/join`.
2. **`GET /rooms/active`** para la pantalla de amigos: resuelve el usuario, pide
   su lista de amigos a core, la cruza con los hosts activos del WebSocket
   (conjunto chico), y filtra por permiso **antes** de devolver la metadata.
3. **Aviso al host cuando alguien toca tune in**, para que empiece a publicar
   desde la posición actual. El oyente entra a mitad de canción, que es justo la
   semántica de "tune in" (como una radio).

### Backend — `soundvibe-core`

4. ~~**Endpoint de permisos en lote**: dada una lista de hosts, cuáles puede
   escuchar el usuario. Una llamada en vez de N, porque la pantalla de amigos se
   refresca seguido.~~ **HECHO** — `POST /internal/listening-permissions`,
   documentado en el README. Comparte la función de decisión con el endpoint
   individual (no hay dos implementaciones de las reglas) y resuelve todo el
   lote en una query en vez de 3 por host. Es lo que signaling debe usar para
   filtrar la metadata de presencia antes de mandarla al cliente.

### Cliente (KMP)

5. ~~**Inyectar el PCM del reproductor propio en LiveKit** en lugar del
   micrófono.~~ **Replanteado y construido en parte.** La investigación mostró
   que la premisa original era imposible: no hay forma de publicar audio desde
   el SDK de Android sin abrir el micrófono (ver decisión 5 arriba). La
   arquitectura quedó así, y ya está construida salvo el pegamento:

   ```
   teléfono: TeeAudioProcessor → PlayerAudioTap → MediaCodec Opus @128kbps
                                                       ↓ WebSocket ~128 kbps
                                 signaling  GET /rooms/broadcast
                                                       ↓ WriteSample, sin recodificar
                                              room de LiveKit → oyentes
   ```

   Hecho: el tap y el codificador en `soundvibe/shared/.../data/streaming/`, y
   el relay en `soundvibe-media/signaling/internal/relay/` con su endpoint.
   El SFU sigue sin transcodificar, así que la capacidad sigue siendo la de más
   abajo (limitada por red, no por CPU). Se descartó LiveKit Ingress justamente
   por lo contrario: transcodifica con GStreamer y su propio presupuesto de
   admisión cuenta ~2 núcleos por host, además de un issue abierto de 10-15 s de
   demora en ingest de solo audio.

   El cliente ya empuja los frames: `BroadcastClient` (Ktor, en `commonMain`) y
   `Broadcaster`, que junta tap + codificador + socket. `/rooms/join` ya solo
   emite tokens de oyente, y entrar al room propio responde 409: el relay ya está
   ahí con la identidad del host, y dos participantes con la misma identidad se
   pisan.

   **`minSdk` subido de 24 a 29** (2026-08-12), porque `MediaCodec` ganó el
   codificador de Opus en Android 10 y la alternativa era empaquetar libopus por
   NDK — el mismo trabajo de C++/JNI que se estaba evitando, por menos.

   El lado del oyente también está: `TuneInSession`, un suscriptor común de
   LiveKit, con una máquina de estados chica (Connecting / Listening / HostLeft /
   Failed) porque "el host paró" y "la app se rompió" suenan igual — a silencio —
   y hay que poder distinguirlos en la UI.

   **Trampa encontrada y cerrada:** el SDK de Android de LiveKit declara
   `RECORD_AUDIO` y `CAMERA` en su propio manifest (es la misma librería de
   videollamadas). El merge los habría metido en la app y la ficha de la tienda
   habría avisado que un reproductor de música quiere micrófono y cámara —
   justo lo que no se quiere. El manifest de `androidApp` los saca con
   `tools:node="remove"`, y está verificado sobre el manifest fusionado (debug y
   release): no aparecen. Sí entra `MODIFY_AUDIO_SETTINGS`, que es normal y no
   pide nada.

   Falta para que se escuche: que la UI llame a `Broadcaster.start()` y a
   `TuneInSession.start()` con la URL y el access token (necesita la capa HTTP).

## Casos que hay que manejar (hoy nadie los cubre)

- **El host deja de reproducir o cierra la app mientras alguien lo escucha.** Los
  oyentes quedan en una room sin audio, en silencio y sin enterarse. Con la capa
  de presencia se resuelve casi gratis (el host desaparece de los activos); sin
  eso es silencio inexplicable, que el usuario lee como "la app está rota".
- **Un host no puede escuchar y transmitir a la vez**: hoy el host recibe
  `canSubscribe: false`. Probablemente correcto (está escuchando su propia
  música), pero si algún día se quiere "escuchar juntos", ese grant cambia.
- **Presencia obsoleta** si el teléfono pierde conexión sin cerrar el WebSocket:
  hace falta heartbeat o timeout, o la pantalla muestra gente activa que no lo
  está.

## Capacidad, para referencia

El costo lo determina el **fan-out**, no la cantidad de hosts. Con Opus a
128 kbps: el egreso son `oyentes_totales × 128 kbps`. Techo del VPS
(200 Mbit/s): **~1.500 streams simultáneos**; a 192 kbps, ~1.000. Con 100 hosts y
pocos oyentes cada uno se está lejos. El SFU **no transcodifica**, así que el
cuello es la red primero, el packet rate después, y el CPU bastante más lejos.
Revisar la política de fair use de tráfico de Contabo antes de escalar: un stream
de 128 kbps son ~58 MB/hora.

## Lo que NO cambia

Los permisos, los tokens de LiveKit, los grants por rol y la revocación en vivo
ya están construidos y verificados, y sirven igual para este modelo. El host pide
su token cuando le toca publicar, sea al empezar a escuchar o cuando llega el
primer oyente.
