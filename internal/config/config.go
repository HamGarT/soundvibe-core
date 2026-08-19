// Package config carga la configuracion del servicio desde variables de
// entorno. No hay archivo de configuracion: en Docker todo entra por env,
// y en local se usa un .env cargado por el shell o por docker compose.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Env  string
	Port string

	DB  DBConfig
	JWT JWTConfig

	InternalAPIKey     string
	CORSAllowedOrigins []string

	// SignalingInternalURL es la base de soundvibe-media/signaling, que se avisa
	// cuando cambian los permisos para que eche de los rooms a quien los perdio.
	//
	// Opcional: vacia deja la revocacion en vivo deshabilitada y el servicio
	// funciona igual, con la limitacion de que el permiso solo se valida al
	// entrar al room. Se avisa en el log al arrancar.
	SignalingInternalURL string

	// FCMCredentials es el JSON de la cuenta de servicio de Firebase con el que
	// se firman los envios a FCM. Se carga de FCM_CREDENTIALS_FILE (un archivo
	// montado, que es lo que hace el compose) o de FCM_CREDENTIALS_JSON (el
	// contenido pegado, para un PaaS que solo ofrece variables).
	//
	// Opcional: vacia deja los avisos push deshabilitados y el servicio arranca
	// igual. Registrar dispositivos y silenciar amigos siguen andando; lo unico
	// que no pasa es el envio. Se avisa en el log al arrancar.
	FCMCredentials []byte

	// LiveNoticeCooldown es cuanto tiene que pasar entre dos avisos de "empezo
	// a compartir" del mismo host.
	//
	// Es el numero que decide si esta funcion se quiere o se desinstala: sin el,
	// un telefono que entra y sale de cobertura le manda un aviso a todos sus
	// amigos cada vez que reconecta.
	LiveNoticeCooldown time.Duration

	// Rate limit por IP de /auth/login y /auth/register. Configurable porque
	// los tests de integracion necesitan un limite alto: todos sus requests
	// salen de la misma IP.
	AuthRateLimitPerMinute int
	AuthRateLimitBurst     int
}

type DBConfig struct {
	Host     string
	Port     string
	Name     string
	User     string
	Password string
	SSLMode  string
	MaxConns int32
}

type JWTConfig struct {
	AccessSecret  []byte
	RefreshSecret []byte
	AccessTTL     time.Duration
	RefreshTTL    time.Duration
}

// DSN construye la URL de conexion para pgx.
func (d DBConfig) DSN() string {
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=%s",
		url.QueryEscape(d.User), url.QueryEscape(d.Password),
		d.Host, d.Port, d.Name, d.SSLMode)
}

// Load lee el entorno y valida lo indispensable. Devuelve error en vez de
// hacer os.Exit para que los tests puedan ejercitar la validacion.
func Load() (Config, error) {
	cfg := Config{
		Env:  env("APP_ENV", "development"),
		Port: env("PORT", "8091"),
		DB: DBConfig{
			Host:     env("CORE_DB_HOST", "localhost"),
			Port:     env("CORE_DB_PORT", "5432"),
			Name:     env("CORE_DB_NAME", "soundvibe_core"),
			User:     env("CORE_DB_USER", "soundvibe"),
			Password: os.Getenv("CORE_DB_PASSWORD"),
			SSLMode:  env("CORE_DB_SSLMODE", "disable"),
		},
		InternalAPIKey:       os.Getenv("INTERNAL_API_KEY"),
		SignalingInternalURL: strings.TrimRight(strings.TrimSpace(os.Getenv("SIGNALING_INTERNAL_URL")), "/"),
	}

	credentials, err := loadFCMCredentials()
	if err != nil {
		return Config{}, err
	}
	cfg.FCMCredentials = credentials

	cooldownMinutes, err := envInt("LIVE_NOTICE_COOLDOWN_MINUTES", 45)
	if err != nil {
		return Config{}, err
	}
	cfg.LiveNoticeCooldown = time.Duration(cooldownMinutes) * time.Minute

	maxConns, err := envInt("CORE_DB_MAX_CONNS", 10)
	if err != nil {
		return Config{}, err
	}
	cfg.DB.MaxConns = int32(maxConns)

	if cfg.AuthRateLimitPerMinute, err = envInt("AUTH_RATE_LIMIT_PER_MINUTE", 10); err != nil {
		return Config{}, err
	}
	if cfg.AuthRateLimitBurst, err = envInt("AUTH_RATE_LIMIT_BURST", 5); err != nil {
		return Config{}, err
	}

	accessTTL, err := envInt("JWT_ACCESS_TTL_MINUTES", 15)
	if err != nil {
		return Config{}, err
	}
	refreshTTL, err := envInt("JWT_REFRESH_TTL_DAYS", 30)
	if err != nil {
		return Config{}, err
	}
	cfg.JWT = JWTConfig{
		AccessSecret:  []byte(os.Getenv("JWT_ACCESS_SECRET")),
		RefreshSecret: []byte(os.Getenv("JWT_REFRESH_SECRET")),
		AccessTTL:     time.Duration(accessTTL) * time.Minute,
		RefreshTTL:    time.Duration(refreshTTL) * 24 * time.Hour,
	}

	if origins := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGINS")); origins != "" {
		for _, o := range strings.Split(origins, ",") {
			if o = strings.TrimSpace(o); o != "" {
				cfg.CORSAllowedOrigins = append(cfg.CORSAllowedOrigins, o)
			}
		}
	}

	var missing []string
	if cfg.DB.Password == "" {
		missing = append(missing, "CORE_DB_PASSWORD")
	}
	if len(cfg.JWT.AccessSecret) < 32 {
		missing = append(missing, "JWT_ACCESS_SECRET (minimo 32 caracteres)")
	}
	if len(cfg.JWT.RefreshSecret) < 32 {
		missing = append(missing, "JWT_REFRESH_SECRET (minimo 32 caracteres)")
	}
	if len(cfg.InternalAPIKey) < 16 {
		missing = append(missing, "INTERNAL_API_KEY (minimo 16 caracteres)")
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("configuracion invalida, falta o es debil: %s",
			strings.Join(missing, ", "))
	}

	return cfg, nil
}

// loadFCMCredentials lee las credenciales de la cuenta de servicio, del
// archivo o de la variable, lo que este configurado.
//
// El archivo gana si estan los dos: es la forma segura — un secreto montado no
// sale en `docker inspect` ni en el log de arranque de un orquestador, y una
// variable de entorno si.
func loadFCMCredentials() ([]byte, error) {
	if path := strings.TrimSpace(os.Getenv("FCM_CREDENTIALS_FILE")); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			// Configurar la ruta y que no exista es un error de despliegue, no
			// una eleccion de no usar push: arrancar en silencio sin avisos
			// seria descubrirlo semanas despues.
			return nil, fmt.Errorf("no se pudo leer FCM_CREDENTIALS_FILE (%s): %w", path, err)
		}
		return raw, nil
	}
	if raw := strings.TrimSpace(os.Getenv("FCM_CREDENTIALS_JSON")); raw != "" {
		return []byte(raw), nil
	}
	return nil, nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s debe ser un entero: %w", key, err)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%s debe ser mayor que cero", key)
	}
	return n, nil
}
