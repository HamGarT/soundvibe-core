#!/usr/bin/env bash
#
# Smoke test del despliegue: recorre el flujo completo contra los dos servicios
# ya levantados y falla con codigo != 0 si algo no responde como debe.
#
# Crea dos usuarios de prueba con nombres aleatorios. No borra nada: quedan en
# la base como cualquier otro usuario (ver el final del script para limpiarlos).
#
# Uso:
#   INTERNAL_API_KEY=... ./scripts/smoke-test.sh
#   CORE_URL=https://api.tudominio.com SIGNALING_URL=https://signaling.tudominio.com \
#     INTERNAL_API_KEY=... ./scripts/smoke-test.sh
#
# Sin argumentos apunta a los puertos locales del VPS (loopback), que es donde
# escuchan los contenedores detras de Caddy.

set -uo pipefail

CORE_URL="${CORE_URL:-http://127.0.0.1:8091}"
SIGNALING_URL="${SIGNALING_URL:-http://127.0.0.1:8092}"
INTERNAL_API_KEY="${INTERNAL_API_KEY:-}"

PASS=0
FAIL=0

green() { printf '\033[32m%s\033[0m\n' "$1"; }
red()   { printf '\033[31m%s\033[0m\n' "$1"; }
bold()  { printf '\033[1m%s\033[0m\n' "$1"; }

# check <descripcion> <esperado> <obtenido>
check() {
  if [ "$2" = "$3" ]; then
    green "  OK   $1 ($3)"
    PASS=$((PASS + 1))
  else
    red   "  FALLA $1: se esperaba $2, se obtuvo $3"
    FAIL=$((FAIL + 1))
  fi
}

# json_field <json> <campo> — extrae un campo string sin depender de jq.
json_field() {
  printf '%s' "$1" | grep -o "\"$2\":\"[^\"]*" | head -1 | cut -d'"' -f4
}

# status_of <metodo> <url> [datos] [header...]
status_of() {
  local method="$1" url="$2" data="${3:-}"
  shift 3 2>/dev/null || shift 2
  local args=(-s -o /dev/null -w '%{http_code}' -X "$method" "$url")
  [ -n "$data" ] && args+=(-H 'Content-Type: application/json' -d "$data")
  for h in "$@"; do args+=(-H "$h"); done
  curl "${args[@]}"
}

bold "== Smoke test de SoundVibe =="
echo "  core:      $CORE_URL"
echo "  signaling: $SIGNALING_URL"
echo

if [ -z "$INTERNAL_API_KEY" ]; then
  red "Falta INTERNAL_API_KEY. Sacala del .env de soundvibe-core:"
  red "  INTERNAL_API_KEY=\$(grep ^INTERNAL_API_KEY= .env | cut -d= -f2-) ./scripts/smoke-test.sh"
  exit 2
fi

# --- 1. Health -------------------------------------------------------------
bold "1. Health de los dos servicios"
check "core /health" "200" "$(status_of GET "$CORE_URL/health")"

SIG_HEALTH=$(curl -s "$SIGNALING_URL/health")
check "signaling /health" "200" "$(status_of GET "$SIGNALING_URL/health")"
if printf '%s' "$SIG_HEALTH" | grep -q '"core":"ok"'; then
  green "  OK   signaling alcanza a core"
  PASS=$((PASS + 1))
else
  red "  FALLA signaling NO alcanza a core: $SIG_HEALTH"
  red "        revisar CORE_BASE_URL y que los dos stacks compartan la red"
  FAIL=$((FAIL + 1))
fi
echo

# --- 2. Registro -----------------------------------------------------------
bold "2. Registro de dos usuarios de prueba"
SUFFIX=$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')
PASSWORD="smoke-test-password-$SUFFIX"
USER_A="smokea$SUFFIX"
USER_B="smokeb$SUFFIX"

REG_A=$(curl -s -X POST "$CORE_URL/auth/register" -H 'Content-Type: application/json' \
  -d "{\"username\":\"$USER_A\",\"email\":\"$USER_A@smoke.test\",\"password\":\"$PASSWORD\"}")
REG_B=$(curl -s -X POST "$CORE_URL/auth/register" -H 'Content-Type: application/json' \
  -d "{\"username\":\"$USER_B\",\"email\":\"$USER_B@smoke.test\",\"password\":\"$PASSWORD\"}")

A_ID=$(json_field "$REG_A" id);  A_TOK=$(json_field "$REG_A" access_token)
B_ID=$(json_field "$REG_B" id);  B_TOK=$(json_field "$REG_B" access_token)

if [ -z "$A_ID" ] || [ -z "$B_ID" ] || [ -z "$A_TOK" ] || [ -z "$B_TOK" ]; then
  red "  FALLA no se pudo registrar. Respuesta de core:"
  red "        $REG_A"
  red "        Si dice 'internal_error', revisar que las migraciones esten aplicadas."
  exit 1
fi
green "  OK   $USER_A = $A_ID"
green "  OK   $USER_B = $B_ID"
PASS=$((PASS + 2))
echo

# --- 3. Perfil -------------------------------------------------------------
bold "3. Perfil y auth"
check "GET /users/me con token" "200" \
  "$(status_of GET "$CORE_URL/users/me" "" "Authorization: Bearer $A_TOK")"
check "GET /users/me sin token" "401" "$(status_of GET "$CORE_URL/users/me")"
check "perfil publico del otro" "200" \
  "$(status_of GET "$CORE_URL/users/$USER_B" "" "Authorization: Bearer $A_TOK")"
echo

# --- 4. Endpoints internos -------------------------------------------------
bold "4. Endpoints internos (API key compartida)"
check "introspect con la API key" "200" \
  "$(status_of POST "$CORE_URL/internal/introspect" "{\"access_token\":\"$A_TOK\"}" \
     "X-Internal-Api-Key: $INTERNAL_API_KEY")"
check "introspect sin la API key" "401" \
  "$(status_of POST "$CORE_URL/internal/introspect" "{\"access_token\":\"$A_TOK\"}")"
echo

# --- 5. Permiso antes de ser amigos ---------------------------------------
bold "5. Sin amistad no hay permiso"
check "listening-permission sin amistad" "403" \
  "$(status_of GET "$CORE_URL/internal/listening-permission?host=$A_ID&listener=$B_ID" "" \
     "X-Internal-Api-Key: $INTERNAL_API_KEY")"
check "join al room de A siendo extraño" "403" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "{\"host_id\":\"$A_ID\"}" \
     "Authorization: Bearer $B_TOK")"
echo

# --- 6. Room propio --------------------------------------------------------
bold "6. Cada uno puede abrir su propio room"
JOIN_SELF=$(curl -s -X POST "$SIGNALING_URL/rooms/join" -H "Authorization: Bearer $A_TOK")
check "join propio" "200" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "" "Authorization: Bearer $A_TOK")"
check "rol de host" "host" "$(json_field "$JOIN_SELF" role)"

LK_TOKEN=$(json_field "$JOIN_SELF" token)
if [ -n "$LK_TOKEN" ]; then
  CLAIMS=$(printf '%s' "$LK_TOKEN" | cut -d. -f2 | tr '_-' '/+' | base64 -d 2>/dev/null)
  if printf '%s' "$CLAIMS" | grep -q '"canPublish":true'; then
    green "  OK   el host puede publicar (canPublish:true)"
    PASS=$((PASS + 1))
  else
    red "  FALLA el token del host no permite publicar: $CLAIMS"
    FAIL=$((FAIL + 1))
  fi
else
  red "  FALLA no se emitio token de LiveKit"
  FAIL=$((FAIL + 1))
fi
echo

# --- 7. Amistad ------------------------------------------------------------
bold "7. Solicitud y aceptacion de amistad"
REQ=$(curl -s -X POST "$CORE_URL/friendships/requests" -H "Authorization: Bearer $A_TOK" \
  -H 'Content-Type: application/json' -d "{\"addressee_id\":\"$B_ID\"}")
F_ID=$(json_field "$REQ" id)
check "estado inicial" "pending" "$(json_field "$REQ" status)"
check "aceptar" "200" \
  "$(status_of POST "$CORE_URL/friendships/$F_ID/accept" "" "Authorization: Bearer $B_TOK")"
echo

# --- 8. Join como oyente ---------------------------------------------------
bold "8. Siendo amigos, B entra como oyente al room de A"
JOIN_B=$(curl -s -X POST "$SIGNALING_URL/rooms/join" -H "Authorization: Bearer $B_TOK" \
  -H 'Content-Type: application/json' -d "{\"host_id\":\"$A_ID\"}")
check "join permitido" "200" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "{\"host_id\":\"$A_ID\"}" \
     "Authorization: Bearer $B_TOK")"
check "rol de oyente" "listener" "$(json_field "$JOIN_B" role)"
check "room del host" "listen:$A_ID" "$(json_field "$JOIN_B" room)"
check "identity = uuid del oyente" "$B_ID" "$(json_field "$JOIN_B" identity)"

LK_TOKEN_B=$(json_field "$JOIN_B" token)
CLAIMS_B=$(printf '%s' "$LK_TOKEN_B" | cut -d. -f2 | tr '_-' '/+' | base64 -d 2>/dev/null)
# Esto es lo que impide que un oyente meta audio en el room de otro.
if printf '%s' "$CLAIMS_B" | grep -q '"canPublish":false'; then
  green "  OK   el oyente NO puede publicar (canPublish:false)"
  PASS=$((PASS + 1))
else
  red "  FALLA el oyente podria publicar audio en el room ajeno: $CLAIMS_B"
  FAIL=$((FAIL + 1))
fi
if printf '%s' "$CLAIMS_B" | grep -q '"canSubscribe":true'; then
  green "  OK   el oyente puede suscribirse"
  PASS=$((PASS + 1))
else
  red "  FALLA el oyente no puede suscribirse: $CLAIMS_B"
  FAIL=$((FAIL + 1))
fi
echo

# --- 9. Exclusion ----------------------------------------------------------
bold "9. A excluye a B y el permiso se revoca"
check "crear excepcion" "200" \
  "$(status_of PUT "$CORE_URL/permissions/exceptions/$B_ID" '{"excluded":true}' \
     "Authorization: Bearer $A_TOK")"
check "join ahora denegado" "403" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "{\"host_id\":\"$A_ID\"}" \
     "Authorization: Bearer $B_TOK")"
check "sentido inverso sigue permitido" "200" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "{\"host_id\":\"$B_ID\"}" \
     "Authorization: Bearer $A_TOK")"
echo

# --- 10. share_default = nobody -------------------------------------------
bold "10. Apagar el compartir del todo"
check "quitar excepcion" "204" \
  "$(status_of DELETE "$CORE_URL/permissions/exceptions/$B_ID" "" "Authorization: Bearer $A_TOK")"
check "share_default = nobody" "200" \
  "$(status_of PATCH "$CORE_URL/users/me" '{"share_default":"nobody"}' \
     "Authorization: Bearer $A_TOK")"
check "join denegado" "403" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "{\"host_id\":\"$A_ID\"}" \
     "Authorization: Bearer $B_TOK")"
echo

# --- 11. Tokens invalidos --------------------------------------------------
bold "11. Tokens invalidos"
check "join con token basura" "401" \
  "$(status_of POST "$SIGNALING_URL/rooms/join" "" "Authorization: Bearer no-es-un-token")"
check "join sin Authorization" "401" "$(status_of POST "$SIGNALING_URL/rooms/join")"
echo

# --- Resumen ---------------------------------------------------------------
bold "== Resumen =="
green "  $PASS controles OK"
if [ "$FAIL" -gt 0 ]; then
  red "  $FAIL controles FALLARON"
  echo
  red "El despliegue NO esta sano. Revisar los logs:"
  red "  docker compose logs core-api      (en soundvibe-core)"
  red "  docker compose logs signaling     (en soundvibe-media)"
  exit 1
fi

echo
bold "Todo el flujo de permisos funciona."
echo
echo "OJO: esto NO prueba que el audio funcione. El camino de media (UDP) solo se"
echo "verifica con dos clientes reales conectados al SFU. Ver DEPLOY.md, paso 8."
echo
echo "Para borrar los usuarios de prueba:"
echo "  docker compose exec core-db psql -U soundvibe -d soundvibe_core \\"
echo "    -c \"DELETE FROM users WHERE email LIKE '%@smoke.test';\""
