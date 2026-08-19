# Despliegue en el VPS

Runbook completo desde un VPS recien creado hasta los dos stacks corriendo con
TLS. Cubre **soundvibe-core** y **soundvibe-media**, que son repos separados y se
levantan en ese orden.

Objetivo del despliegue: Contabo, 4 vCPU / 8 GB RAM / 150 GB disco, Ubuntu 24.04
LTS, 200 Mbit/s.

> Todo lo que dice `<...>` hay que reemplazarlo. Todo lo que dice
> `cambia-esto` en un `.env` tambien.

---

## 0. Antes de empezar

Tres cosas que conviene tener resueltas antes de tocar el servidor, porque
bloquean pasos mas adelante:

| Que | Para que |
|---|---|
| Un dominio con acceso al DNS | Los clientes moviles rechazan cleartext: hace falta TLS, y para TLS hacen falta dominios |
| Acceso SSH al VPS | Obvio, pero verificar que sea por clave y no por password |
| Los dos repos accesibles desde el VPS | `github.com/HamGarT/soundvibe-core` y `.../soundvibe-media` |

**DNS: crear estos tres registros A apuntando a la IP del VPS.** Hacerlo ahora,
porque la propagacion tarda y Caddy los necesita resueltos en el paso 7:

```
api.<tudominio>          A    <ip-del-vps>
signaling.<tudominio>    A    <ip-del-vps>
livekit.<tudominio>      A    <ip-del-vps>
```

Verificar antes de seguir (desde tu maquina, no desde el VPS):

```bash
dig +short api.<tudominio> signaling.<tudominio> livekit.<tudominio>
```

Las tres tienen que devolver la IP del VPS. Si no, esperar; Let's Encrypt tiene
limite de intentos fallidos y quemarlo obliga a esperar una hora.

---

## 1. Preparar el VPS

```bash
ssh root@<ip-del-vps>
```

### Usuario sin privilegios

Correr los servicios como root no aporta nada y complica la vida.

```bash
adduser --disabled-password --gecos "" soundvibe
usermod -aG sudo soundvibe
mkdir -p /home/soundvibe/.ssh
cp ~/.ssh/authorized_keys /home/soundvibe/.ssh/
chown -R soundvibe:soundvibe /home/soundvibe/.ssh
chmod 700 /home/soundvibe/.ssh
chmod 600 /home/soundvibe/.ssh/authorized_keys
```

Verificar en **otra terminal** que se puede entrar como `soundvibe` antes de
cerrar la sesion de root:

```bash
ssh soundvibe@<ip-del-vps>
```

### Actualizar y poner el reloj en UTC

Todos los timestamps del proyecto son `TIMESTAMPTZ` en UTC; que el host tambien
este en UTC evita confusiones al leer logs.

```bash
sudo apt update && sudo apt upgrade -y
sudo timedatectl set-timezone UTC
```

### Docker

```bash
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker soundvibe
```

Cerrar la sesion SSH y volver a entrar para que el grupo `docker` tome efecto.
Comprobar:

```bash
docker version && docker compose version
```

---

## 2. Firewall

El rango UDP es el paso que se olvida y despues aparece como "conecta pero no se
escucha nada".

```bash
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow OpenSSH
sudo ufw allow 80/tcp          # ACME (Let's Encrypt) y redireccion a 443
sudo ufw allow 443/tcp         # HTTPS y WSS
sudo ufw allow 7881/tcp        # fallback ICE/TCP de LiveKit
sudo ufw allow 50000:50200/udp # media de LiveKit — NO pasa por Caddy
sudo ufw enable
sudo ufw status numbered
```

**8091 y 8092 no se abren.** Los contenedores publican en `127.0.0.1`, y el
unico que entra desde afuera es Caddy. Asi `/internal/*` no queda alcanzable por
IP directa.

---

## 3. Clonar los repos

```bash
cd ~
git clone https://github.com/HamGarT/soundvibe-core.git
git clone https://github.com/HamGarT/soundvibe-media.git
```

El nombre de la carpeta de core no importa para la red de Docker (esta fijada
como `soundvibe-core-net` en su compose), pero mantenerlos asi evita confusion.

---

## 4. Generar los secretos

**Generarlos en el VPS, no en tu maquina.** Cuatro son independientes y dos
tienen que coincidir entre los dos servicios.

```bash
cd ~/soundvibe-core
cp .env.example .env

# Valores independientes
echo "CORE_DB_PASSWORD    = $(openssl rand -base64 36 | tr -d '/+=')"
echo "JWT_ACCESS_SECRET   = $(openssl rand -base64 48)"
echo "JWT_REFRESH_SECRET  = $(openssl rand -base64 48)"

# Valores COMPARTIDOS con soundvibe-media: anotarlos, se usan dos veces
echo "INTERNAL_API_KEY    = $(openssl rand -base64 36)"
echo "LIVEKIT_API_SECRET  = $(openssl rand -base64 48)"
```

> `CORE_DB_PASSWORD` sale sin `/+=` a proposito: va dentro de una URL de conexion
> y aunque el codigo la escapa, un password sin caracteres raros ahorra dolores
> de cabeza al usar `psql` a mano.

Editar `~/soundvibe-core/.env`:

```ini
APP_ENV=production
CORE_DB_PASSWORD=<el generado arriba>
JWT_ACCESS_SECRET=<el generado arriba>
JWT_REFRESH_SECRET=<otro, distinto del anterior>
INTERNAL_API_KEY=<el compartido>
SIGNALING_INTERNAL_URL=http://sv-signaling:8092
CORS_ALLOWED_ORIGINS=
```

> `SIGNALING_INTERNAL_URL` es lo que habilita la **revocacion en vivo**: sin ella
> el permiso se sigue validando al entrar al room, pero a quien ya esta adentro no
> se lo echa cuando pierde el permiso. Si queda vacia, core lo avisa al arrancar.

Editar `~/soundvibe-media/.env` (`cp .env.example .env` primero):

```ini
APP_ENV=production
CORE_BASE_URL=http://sv-core-api:8091
INTERNAL_API_KEY=<EL MISMO que en soundvibe-core>
LIVEKIT_API_KEY=APIsoundvibe
LIVEKIT_API_SECRET=<el compartido de livekit>
LIVEKIT_URL=wss://livekit.<tudominio>
LIVEKIT_API_URL=http://host.docker.internal:7880
CORE_DOMAIN=api.<tudominio>
SIGNALING_DOMAIN=signaling.<tudominio>
LIVEKIT_DOMAIN=livekit.<tudominio>
ACME_EMAIL=<tu-email>
```

Comprobar que las claves compartidas coinciden de verdad — un espacio invisible
al final hace que todos los joins devuelvan `core_unavailable`:

```bash
diff <(grep ^INTERNAL_API_KEY= ~/soundvibe-core/.env) \
     <(grep ^INTERNAL_API_KEY= ~/soundvibe-media/.env) \
  && echo "INTERNAL_API_KEY coincide" || echo "NO COINCIDEN"
```

Permisos, porque ahi viven todos los secretos:

```bash
chmod 600 ~/soundvibe-core/.env ~/soundvibe-media/.env
```

### Credenciales de FCM (avisos push)

Son las que firman los envios a Firebase Cloud Messaging para avisarle a alguien
que un amigo se puso a compartir musica. **No** es el `google-services.json` que
lleva la app: ese es publico y viaja dentro del APK. Esta es la clave privada de
una cuenta de servicio.

En la consola de Firebase, sobre el proyecto de la app:

1. Configuracion del proyecto -> **Cuentas de servicio**.
2. **Generar nueva clave privada** -> se descarga un JSON.
3. Comprobar que esa cuenta tenga el rol **Firebase Cloud Messaging API Admin**
   (Google Cloud -> IAM). Sin el, los envios vuelven 403 y el log lo dice.

Subirlo al VPS a la ruta que espera el compose, y dejarlo solo legible:

```bash
mkdir -p ~/soundvibe-core/secrets
scp soundvibe-firebase-adminsdk.json     soundvibe@<IP>:~/soundvibe-core/secrets/fcm-service-account.json
chmod 600 ~/soundvibe-core/secrets/fcm-service-account.json
```

> El archivo tiene que existir **antes** del primer `docker compose up`. Docker
> crea un directorio cuando el origen de un bind mount no existe, y despues el
> servicio lee un directorio donde esperaba un JSON.

Sin esto core arranca igual y lo avisa en el log: los avisos push quedan
apagados y todo lo demas —login, amigos, permisos, tune in— sigue funcionando.

---

## 5. Levantar soundvibe-core

**Primero este stack**, porque el de media se engancha a su red.

```bash
cd ~/soundvibe-core
docker compose up -d --build
docker compose ps                 # core-db y core-api deben decir healthy
```

Aplicar las migraciones. Es un paso explicito a proposito: el servicio nunca
migra al arrancar.

```bash
make migrate-up
curl -s localhost:8091/health     # {"status":"ok","database":"ok"}
```

Si `core-api` no arranca, el motivo casi siempre esta en la primera linea del
log: valida la configuracion al inicio y se niega a arrancar con secretos
faltantes o debiles.

```bash
docker compose logs core-api | head -20
```

---

## 6. Levantar soundvibe-media (sin TLS todavia)

```bash
cd ~/soundvibe-media
docker compose up -d --build livekit signaling
docker compose ps
curl -s localhost:8092/health     # {"status":"ok","core":"ok"}
```

Si dice `"core":"unreachable"`, el problema es de red entre los stacks:

```bash
docker exec sv-signaling wget -qO- http://sv-core-api:8091/health
docker network inspect soundvibe-core-net --format '{{range .Containers}}{{.Name}} {{end}}'
```

Tienen que aparecer `sv-core-api` y `sv-signaling` en esa red.

---

## 7. TLS con Caddy

Solo cuando los tres dominios resuelvan a la IP del VPS (paso 0).

```bash
cd ~/soundvibe-media
docker compose --profile proxy up -d
docker compose logs -f caddy      # esperar "certificate obtained successfully"
```

Verificar desde **tu maquina**, no desde el VPS:

```bash
curl -s https://api.<tudominio>/health
curl -s https://signaling.<tudominio>/health
curl -i -s https://api.<tudominio>/internal/introspect | head -1   # debe ser 404
```

Ese ultimo 404 es intencional: Caddy no expone `/internal/*` al mundo aunque esas
rutas ya exijan la API key.

---

## 8. Verificar el despliegue

### 8.1 Flujo de permisos (automatico)

```bash
cd ~/soundvibe-core
INTERNAL_API_KEY=$(grep ^INTERNAL_API_KEY= .env | cut -d= -f2-) \
  ./scripts/smoke-test.sh
```

31 controles: registro, login, perfiles, endpoints internos, amistades, join como
host y como oyente, exclusion, `share_default=nobody`, y tokens invalidos.
Ademas decodifica el JWT de LiveKit y comprueba que el oyente tenga
`canPublish:false` — que es lo que impide que meta audio en el room de otro.

Termina en 0 si todo pasa, 1 si algo falla, 2 si falta la API key.

Contra los dominios publicos:

```bash
CORE_URL=https://api.<tudominio> \
SIGNALING_URL=https://signaling.<tudominio> \
INTERNAL_API_KEY=<la clave> ./scripts/smoke-test.sh
```

Borrar los usuarios de prueba cuando termines:

```bash
docker compose exec core-db psql -U soundvibe -d soundvibe_core \
  -c "DELETE FROM users WHERE email LIKE '%@smoke.test';"
```

### 8.2 Audio (manual — nada lo probo todavia)

**Esto es lo unico que ninguna prueba automatica cubre.** El smoke test verifica
que se emitan tokens correctos; que el audio efectivamente viaje depende del
rango UDP, de `use_external_ip` y de host networking, y solo se comprueba con dos
clientes reales.

1. Abrir https://meet.livekit.io en dos dispositivos **en redes distintas** (uno
   en WiFi, otro en datos moviles: asi se ejercita NAT de verdad).
2. Como `LiveKit URL` usar `wss://livekit.<tudominio>`.
3. Generar dos tokens para el **mismo room**, uno de host y uno de oyente:

```bash
# En el VPS, con dos usuarios ya amigos entre si
curl -s -X POST https://signaling.<tudominio>/rooms/join \
  -H "Authorization: Bearer <access token del host>"
curl -s -X POST https://signaling.<tudominio>/rooms/join \
  -H "Authorization: Bearer <access token del oyente>" \
  -H 'Content-Type: application/json' -d '{"host_id":"<uuid del host>"}'
```

4. Conectar los dos y confirmar que el oyente **escucha** al host y que el oyente
   **no puede** publicar.

Si conecta pero no hay audio, en orden de probabilidad:

| Sintoma | Causa tipica |
|---|---|
| Conecta y se corta a los segundos | El rango 50000-50200/udp no esta abierto en `ufw` |
| No conecta desde ninguna red | `network_mode: host` ignorado, o 7880 no llega |
| Conecta solo dentro de la misma red | `use_external_ip: true` falta en `livekit.yaml` |
| Anda en WiFi y no en movil | Falta 7881/tcp (fallback ICE/TCP) |

```bash
docker compose logs livekit | grep -i "ice\|candidate\|external"
```

---

## 9. Backups

**Antes de que entre el primer usuario real.** La base guarda cuentas y hashes de
password; sin backup, un disco perdido es el proyecto perdido.

```bash
sudo mkdir -p /var/backups/soundvibe
sudo chown soundvibe:soundvibe /var/backups/soundvibe

cat > ~/backup-soundvibe.sh <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
DEST=/var/backups/soundvibe
STAMP=$(date -u +%Y%m%d-%H%M%S)
cd "$HOME/soundvibe-core"
docker compose exec -T core-db pg_dump -U soundvibe soundvibe_core \
  | gzip > "$DEST/soundvibe_core-$STAMP.sql.gz"
# Retencion: 14 dias
find "$DEST" -name 'soundvibe_core-*.sql.gz' -mtime +14 -delete
EOF

chmod +x ~/backup-soundvibe.sh
~/backup-soundvibe.sh && ls -lh /var/backups/soundvibe
```

Cron diario a las 03:00 UTC:

```bash
(crontab -l 2>/dev/null; echo "0 3 * * * $HOME/backup-soundvibe.sh") | crontab -
```

Un backup que nunca se restauro no es un backup. Probar la restauracion **ahora**,
contra una base descartable:

```bash
cd ~/soundvibe-core
docker compose exec -T core-db createdb -U soundvibe prueba_restore
gunzip -c /var/backups/soundvibe/soundvibe_core-*.sql.gz \
  | docker compose exec -T core-db psql -U soundvibe -d prueba_restore >/dev/null
docker compose exec -T core-db psql -U soundvibe -d prueba_restore \
  -c "SELECT count(*) FROM users;"
docker compose exec -T core-db dropdb -U soundvibe prueba_restore
```

Y sacar los dumps del VPS periodicamente: un backup en el mismo disco que la base
no protege contra la perdida del disco.

---

## 10. Actualizar despues de un cambio

```bash
cd ~/soundvibe-core
~/backup-soundvibe.sh          # siempre antes de migrar
git pull
docker compose up -d --build
make migrate-up                # solo si hay migraciones nuevas
curl -s localhost:8091/health
```

```bash
cd ~/soundvibe-media
git pull
docker compose up -d --build signaling
curl -s localhost:8092/health
```

Reconstruir `signaling` no corta ninguna sesion de audio en curso: los
participantes ya conectados hablan directo con el SFU. Reiniciar **LiveKit** si
las corta, asi que evitar `up -d --build livekit` con gente conectada.

### Volver atras

```bash
cd ~/soundvibe-core
git log --oneline -5
git checkout <commit-anterior>
docker compose up -d --build
```

Si el commit que se revierte incluia una migracion, revertirla **antes** de
volver el codigo:

```bash
make migrate-down    # revierte una sola migracion
```

---

## 11. Diagnostico rapido

| Sintoma | Donde mirar |
|---|---|
| `core-api` no arranca | `docker compose logs core-api \| head -20`; valida la config al inicio |
| Todos los joins dan `core_unavailable` | `INTERNAL_API_KEY` distinta entre los dos `.env` |
| `signaling` dice `core: unreachable` | Los dos stacks no comparten la red; ver paso 6 |
| Caddy no consigue certificado | DNS sin propagar, o 80/tcp cerrado |
| Login devuelve 429 | Rate limit por IP (10/min). Es correcto; sube con `AUTH_RATE_LIMIT_PER_MINUTE` |
| Apagar el compartir no echa a nadie | Falta `SIGNALING_INTERNAL_URL` en core o `LIVEKIT_API_URL` en signaling; los dos lo avisan al arrancar |
| `no se pudo avisar a signaling` en el log | El cambio se guardo igual; revisar que signaling este arriba y en la misma red |
| Conecta al room pero no hay audio | Firewall UDP; ver tabla del paso 8.2 |
| `relation "users" does not exist` | Faltan las migraciones: `make migrate-up` |
| Nadie recibe el aviso de "un amigo esta escuchando" | Falta `FCM_CREDENTIALS_FILE`; core lo avisa al arrancar. Si esta, mirar `avisos push habilitados` en el log y que el `proyecto_firebase` sea el correcto |
| `FCM respondio 403` en el log | La cuenta de servicio no tiene el rol Firebase Cloud Messaging API Admin |
| Llega el aviso pero no se ve la notificacion | El `channel_id` del servidor (`friends_live`) no coincide con el canal que crea la app; Android la descarta sin decir nada |
| Un amigo recibe avisos de mas | `LIVE_NOTICE_COOLDOWN_MINUTES` muy bajo, o el telefono del host reconectando seguido |

Logs en vivo:

```bash
cd ~/soundvibe-core  && docker compose logs -f core-api
cd ~/soundvibe-media && docker compose logs -f signaling
cd ~/soundvibe-media && docker compose logs -f livekit
```

Los dos servicios Go loguean en JSON, asi que se pueden filtrar:

```bash
docker compose logs signaling | grep '"level":"ERROR"'
```

---

## 12. Lo que queda pendiente por decision, no por olvido

- **El rate limit es en memoria.** Correcto con un solo contenedor de API. Con
  varias replicas cada una cuenta por separado y el limite efectivo se multiplica.
- **`middleware.RealIP` esta activo.** Correcto detras de Caddy. Si algun dia se
  expone `core-api` directo a internet, hay que sacarlo: el cliente podria
  falsear su IP y esquivar el rate limit.
- **Sin monitoreo.** `/health` esta listo para que lo consulte algo externo
  (Uptime Kuma, healthchecks.io), pero no hay nada configurado.
