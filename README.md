# soundvibe-core

Backend de usuarios, autenticacion, amistades y permisos de escucha de
SoundVibe.

Este servicio responde dos preguntas y nada mas: **"¿quien es este usuario?"** y
**"¿puede X ver la actividad de Y?"**. No toca audio ni WebRTC: el audio lo
maneja LiveKit y los rooms los maneja el servicio `signaling` de
`soundvibe-media`. Tampoco tiene relacion alguna con Combiyki, que es otro
proyecto con su propio Postgres y su propio stack.

## Stack

| Pieza | Eleccion |
|---|---|
| Lenguaje | Go 1.25 (binario estatico, imagen final alpine) |
| HTTP | `net/http` + `chi` |
| Base de datos | PostgreSQL 16, contenedor y volumen propios |
| Migraciones | `golang-migrate`, versionadas, aplicadas a mano |
| Acceso a datos | `sqlc` (SQL plano, codigo generado type-safe) |
| Auth | JWT propio HS256 (15 min) + refresh token opaco revocable (30 dias) |
| Passwords | `bcrypt` costo 12 |
| Validacion | `go-playground/validator` |
| Tests | `testing` + Postgres real via `testcontainers-go` |

## Estructura

```
cmd/server/            punto de entrada
internal/
  config/              carga y validacion de env vars
  db/
    migrations/        archivos .sql de golang-migrate (embebidos para tests)
    sqlc/              queries/*.sql + codigo generado
    pool.go            pool de pgx
  auth/                JWT, bcrypt, middlewares, rate limit, endpoints /auth
  users/               perfil propio y perfil publico
  friendships/         solicitudes y relaciones de amistad
  permissions/         excepciones y decision de permiso de escucha
  httpserver/          router, middlewares comunes, /health
  httpx/               helpers JSON y tipo de error de API
  apitest/             tests de integracion que entran por HTTP
  testutil/            Postgres de test + migraciones
```

## Puesta en marcha

Para desplegar en el VPS, seguir **[DEPLOY.md](DEPLOY.md)**: cubre los dos stacks
de punta a punta, desde un servidor recien creado hasta TLS funcionando.

Para desarrollo local basta lo que sigue. Requisitos: solo Docker. Ni Go, ni
`sqlc`, ni `migrate` hacen falta en la maquina — el `Makefile` los corre en
contenedores.

```bash
cp .env.example .env
# Generar secretos de verdad antes de seguir:
openssl rand -base64 48   # para JWT_ACCESS_SECRET
openssl rand -base64 48   # para JWT_REFRESH_SECRET
openssl rand -base64 32   # para INTERNAL_API_KEY (mismo valor en soundvibe-media)

make up            # levanta core-db + core-api
make migrate-up    # aplica las 4 migraciones
curl localhost:8091/health
```

El servicio **no migra al arrancar**: las migraciones son un paso explicito
(`make migrate-up`), para que un despliegue no altere el esquema por accidente.

### Comandos utiles

```bash
make help          # lista todos los targets
make test-ci       # levanta un Postgres efimero, corre la suite y limpia
make sqlc          # regenera el codigo tras editar internal/db/sqlc/queries/*.sql
make vet fmt       # analisis estatico y formato
make logs          # sigue los logs de la API
```

## API

Todas las respuestas son JSON. Los errores tienen forma estable:

```json
{ "error": { "code": "validation_failed", "message": "...", "fields": { "email": "debe ser un email valido" } } }
```

Las rutas marcadas con auth esperan `Authorization: Bearer <access_token>`.

### Auth

| Metodo | Ruta | Auth | Descripcion |
|---|---|---|---|
| POST | `/auth/register` | No | Crea usuario y devuelve tokens (201) |
| POST | `/auth/login` | No | Devuelve access + refresh token |
| POST | `/auth/refresh` | Refresh token en el body | Rota el refresh y emite un access nuevo |
| POST | `/auth/logout` | Si | Revoca un refresh token, o todos si no se manda ninguno |

`/auth/register` y `/auth/login` tienen rate limit por IP (10/min, burst 5 por
defecto; configurable con `AUTH_RATE_LIMIT_PER_MINUTE` y `AUTH_RATE_LIMIT_BURST`).

### Usuarios

| Metodo | Ruta | Auth | Descripcion |
|---|---|---|---|
| GET | `/users/me` | Si | Perfil propio (incluye email y share_default) |
| PATCH | `/users/me` | Si | Edita `display_name`, `avatar_url`, `share_default` |
| GET | `/users/{username}` | Si | Perfil publico de otro usuario |

En el PATCH, un campo ausente no se toca y un string vacio **borra** el valor.
El perfil publico nunca incluye email ni configuracion de privacidad.

### Amistades

| Metodo | Ruta | Auth | Descripcion |
|---|---|---|---|
| POST | `/friendships/requests` | Si | Envia solicitud (`addressee_id`) |
| POST | `/friendships/{id}/accept` | Si | Acepta (solo el destinatario) |
| POST | `/friendships/{id}/reject` | Si | Rechaza o cancela; borra la fila |
| DELETE | `/friendships/{id}` | Si | Elimina la amistad (cualquiera de los dos) |
| GET | `/friendships` | Si | Amigos aceptados |
| GET | `/friendships/requests/pending` | Si | Solicitudes recibidas sin responder |

Una amistad es **una sola fila** para el par, sin importar quien la inicio. Un
indice unico sobre el par normalizado evita que A→B y B→A existan a la vez.

### Permisos de compartir

| Metodo | Ruta | Auth | Descripcion |
|---|---|---|---|
| GET | `/permissions/exceptions` | Si | Excepciones propias |
| PUT | `/permissions/exceptions/{friend_id}` | Si | Crea o actualiza (`excluded`: bool) |
| DELETE | `/permissions/exceptions/{friend_id}` | Si | Quita la excepcion (vuelve al default) |

Solo se admiten excepciones sobre **amigos aceptados**: sin amistad el permiso
se deniega igual y la fila quedaria sin efecto.

### Endpoint interno

| Metodo | Ruta | Auth | Descripcion |
|---|---|---|---|
| GET | `/internal/listening-permission?host={id}&listener={id}` | `X-Internal-Api-Key` | 200 si puede escuchar, 403 si no |
| POST | `/internal/listening-permissions` | `X-Internal-Api-Key` | Lo mismo para varios hosts de una vez |
| POST | `/internal/introspect` | `X-Internal-Api-Key` | Resuelve un access token a `{user_id, username, share_default}` |

Es comunicacion servicio-a-servicio: **no acepta JWT de usuario**, solo la API
key compartida (`INTERNAL_API_KEY`), comparada en tiempo constante.

`/internal/introspect` existe para que `soundvibe-media/signaling` pueda
autenticar usuarios **sin tener `JWT_ACCESS_SECRET`**: al ser HS256 (simetrico),
compartir ese secreto le daria a signaling la capacidad de emitir tokens en
nombre de cualquier usuario. Con este endpoint el secreto de firma vive en un
solo servicio, a costa de un request HTTP por join. No devuelve el email: otro
servicio no necesita datos personales que no usa.

El cuerpo de `/internal/listening-permission` trae el motivo en ambos casos:

```bash
curl -i -H "X-Internal-Api-Key: $INTERNAL_API_KEY" \
  "localhost:8091/internal/listening-permission?host=$HOST_ID&listener=$LISTENER_ID"
# {"allowed":false,"reason":"explicitly_excluded"}
```

Logica de decision, en orden:

1. No son amigos con `status='accepted'` → **403** (`not_friends`).
2. `share_default = nobody` → **403** (`sharing_disabled`).
3. `share_default = all_friends` → permite, salvo excepcion `excluded=true`
   (`explicitly_excluded`).
4. `share_default = selected_only` → deniega (`not_selected`), salvo excepcion
   `excluded=false` (`explicitly_included`).

El host consultandose a si mismo siempre puede (`self`), incluso con el
compartir apagado: es su propia actividad, por ejemplo al reconectar desde otro
dispositivo. Un `share_default` desconocido **falla cerrado** (500), nunca
permite por defecto.

#### Consulta en lote

La pantalla de amigos necesita saber de cuales de sus amigos activos puede
mostrar actividad, y se refresca seguido. Preguntar de a uno serian N llamadas
HTTP y 3N queries cada vez, asi que hay una version en lote:

```bash
curl -s -X POST -H "X-Internal-Api-Key: $INTERNAL_API_KEY" \
  -H 'Content-Type: application/json' \
  -d "{\"listener\":\"$LISTENER_ID\",\"hosts\":[\"$HOST_A\",\"$HOST_B\"]}" \
  localhost:8091/internal/listening-permissions
# {"listener":"...","results":[
#   {"host_id":"...","allowed":true,"reason":"default_all_friends"},
#   {"host_id":"...","allowed":false,"reason":"explicitly_excluded"}]}
```

Aplica **exactamente las mismas reglas** que el endpoint individual — la logica
de decision vive en una sola funcion que ambos comparten, para que no puedan
divergir; hay un test que compara las dos rutas sobre toda la matriz. Detalles:

- Responde siempre **200**: el resultado es una mezcla de permitidos y
  denegados, el status no puede representarlo. La decision va en cada elemento.
- El resultado conserva el **orden de llegada** de `hosts`, deduplicado.
- Un host inexistente se responde `not_friends`, sin revelar si la cuenta
  existe.
- `hosts` vacio devuelve `results: []`; mas de **200** hosts se rechaza con 400.
- Va por POST y no por query string porque 200 UUIDs son ~7 KB.

La metadata de presencia tiene que pasar por este filtro **antes** de salir
hacia el cliente: si la pantalla de amigos muestra "Ana esta escuchando X" a
alguien que Ana excluyo, se filtro su actividad por la UI mientras se bloqueaba
su audio con cuidado.

### Revocacion en vivo

El permiso se valida al entrar al room, asi que cambiar los permisos no alcanza
para cortarle el audio a quien ya esta adentro. Cuando `SIGNALING_INTERNAL_URL`
esta configurada, core avisa a `soundvibe-media/signaling` (`POST
/internal/revoke`) y este expulsa del SFU a quien perdio el permiso. Se avisa en
tres momentos:

| Cambio | Rooms a revisar |
|---|---|
| `PATCH /users/me` con `share_default` | El del propio usuario |
| `PUT` / `DELETE` de una excepcion | El del propio usuario |
| `DELETE /friendships/{id}` | **Los dos**: la amistad se rompe en ambos sentidos |

Es **best-effort a proposito**: la base de datos es la fuente de verdad y el
cambio se guarda igual si signaling esta caido. En el peor caso degrada a "se
revalida en el proximo join". Nada de esto puede hacer fallar el request del
usuario, y el aviso sale en una goroutine con contexto propio — colgarlo del
contexto del request lo cancelaria justo al responder.

## Base de datos

Cuatro migraciones: `users`, `friendships`, `listening_share_exceptions`,
`refresh_tokens`. Todos los timestamps son `TIMESTAMPTZ` en UTC.

`refresh_tokens` guarda solo un **HMAC-SHA256** del token (con
`JWT_REFRESH_SECRET` como clave), nunca el valor en claro: un volcado de la
tabla no alcanza para reconstruir tokens validos. Cada uso de `/auth/refresh`
rota el token y revoca el anterior.

Para entrar con psql al Postgres del stack (publicado solo en loopback):

```bash
docker compose exec core-db psql -U soundvibe -d soundvibe_core
```

## Tests

```bash
make test-ci
```

Son tests de integracion contra un Postgres real y entran por HTTP, igual que la
app movil o el servicio de signaling — no hay mocks de la base de datos, porque
casi toda la logica de este servicio son constraints y condiciones en las
queries.

Por defecto `testutil` levanta el Postgres con `testcontainers-go`. Si esta
seteada `TEST_DATABASE_URL`, se usa esa base en su lugar: es lo que permite
correr la suite dentro de un contenedor sin Docker-in-Docker (que es lo que hace
`make test`).

El test mas importante es `TestListeningPermissionMatrix`, que cubre las nueve
combinaciones de `share_default` × excepcion × amistad.

## Correr todo junto con soundvibe-media (end to end local)

Los dos stacks son independientes y cada uno tiene su compose. Se levantan por
separado y se comunican por HTTP.

```bash
# 1. Este servicio
cd soundvibe-core
make up && make migrate-up

# 2. El stack de media (LiveKit + signaling)
cd ../soundvibe-media
docker compose up -d
```

El `INTERNAL_API_KEY` del `.env` de `soundvibe-core` tiene que ser **exactamente
el mismo** que el que usa `signaling`. Desde el contenedor de signaling, este
servicio se alcanza en `http://sv-core-api:8091` si se conectan las dos redes de
compose, o en `http://<ip-del-host>:8091` en un despliegue simple.

Para el flujo completo:

1. Registrar dos usuarios con `/auth/register`.
2. Hacerlos amigos (`/friendships/requests` + `/friendships/{id}/accept`).
3. Ajustar `share_default` y excepciones a gusto.
4. Verificar la decision con `/internal/listening-permission`.
5. Recien entonces pedir el room en `signaling`, que consultara este endpoint.

El orden importa: el compose de `soundvibe-media` se engancha a la red de este
stack para resolver `sv-core-api`, asi que **este stack se levanta primero**.

`signaling` ya consume los dos endpoints internos y falla cerrado ante cualquier
respuesta que no sea un 200 explicito; ver el README de `soundvibe-media` para el
detalle del flujo de join y los grants de LiveKit.

## Variables de entorno

Ver `.env.example`, que documenta cada una. Las que no tienen default y **el
servicio se niega a arrancar sin ellas**:

- `CORE_DB_PASSWORD`
- `JWT_ACCESS_SECRET` (minimo 32 caracteres)
- `JWT_REFRESH_SECRET` (minimo 32 caracteres, distinto del anterior)
- `INTERNAL_API_KEY` (minimo 16 caracteres)

`SIGNALING_INTERNAL_URL` es opcional: vacia deshabilita la revocacion en vivo, y
el servicio lo avisa al arrancar.

## Decisiones que conviene no revertir sin pensarlo

- **Sin Firebase.** Todo el estado vive en el Postgres propio; se descarto por
  riesgo de costo impredecible.
- **Sin ORM.** `sqlc` genera codigo desde SQL plano: las queries quedan a la
  vista y no hay SQL armado con concatenacion de strings.
- **Sin auto-migracion al arrancar.** Las migraciones son un paso explicito.
- **El rate limit es en memoria.** Alcanza para un contenedor de API. Con varias
  replicas detras de un balanceador cada una contaria por separado, y habria que
  moverlo a Redis.
- **`middleware.RealIP` esta activo.** Correcto detras de un reverse proxy
  propio; si el contenedor quedara expuesto directo a internet hay que sacarlo,
  porque el cliente podria falsear su IP y esquivar el rate limit.

## Fuera de alcance

Audio/WebRTC/LiveKit (vive en `soundvibe-media`), cualquier cosa de Combiyki, y
push notifications (se evaluara mas adelante, probablemente FCM).
