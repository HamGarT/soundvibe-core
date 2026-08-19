// Package testutil arma una base de datos Postgres real para los tests de
// integracion. No hay mocks de la BD a proposito: casi toda la logica de este
// servicio son constraints, upserts y queries con condiciones, y contra un mock
// esos tests no probarian nada.
//
// Por defecto se levanta un contenedor con testcontainers-go. Si la variable
// TEST_DATABASE_URL esta seteada se usa esa base en su lugar, lo que permite
// correr la suite dentro de un contenedor (o en CI) sin Docker-in-Docker.
package testutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/soundvibe/core/internal/db/migrations"
)

// Todas las tablas en orden de borrado seguro (las hijas primero).
var allTables = []string{
	"live_notification_mutes",
	"live_notices",
	"device_tokens",
	"listening_share_exceptions",
	"refresh_tokens",
	"friendships",
	"users",
}

type sharedDB struct {
	pool *pgxpool.Pool
	err  error
}

var (
	once   sync.Once
	shared sharedDB
)

// Pool devuelve un pool contra una base ya migrada, y la deja limpia para el
// test que lo pide.
//
// El contenedor se comparte entre todos los tests del mismo paquete: arrancar
// Postgres cuesta segundos, y limpiar las tablas cuesta milisegundos.
func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	once.Do(func() {
		shared.pool, shared.err = setup()
	})
	if shared.err != nil {
		t.Fatalf("no se pudo preparar la base de datos de test: %v", shared.err)
	}

	Truncate(t, shared.pool)
	return shared.pool
}

// Truncate borra los datos de todas las tablas dejando el esquema intacto.
func Truncate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// CASCADE cubre las foreign keys; RESTART IDENTITY no hace falta porque
	// todas las PK son UUID generados por gen_random_uuid().
	stmt := fmt.Sprintf("TRUNCATE TABLE %s CASCADE", strings.Join(allTables, ", "))
	if _, err := pool.Exec(ctx, stmt); err != nil {
		t.Fatalf("no se pudieron limpiar las tablas: %v", err)
	}
}

func setup() (*pgxpool.Pool, error) {
	ctx := context.Background()

	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		var err error
		dsn, err = startContainer(ctx)
		if err != nil {
			return nil, err
		}
	}

	if err := applyMigrations(dsn); err != nil {
		return nil, err
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("no se pudo abrir el pool de test: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("la base de test no responde: %w", err)
	}
	return pool, nil
}

func startContainer(ctx context.Context) (string, error) {
	container, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("soundvibe_core_test"),
		tcpostgres.WithUsername("soundvibe"),
		tcpostgres.WithPassword("test-password"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(90*time.Second),
		),
	)
	if err != nil {
		return "", fmt.Errorf("no se pudo levantar el contenedor de Postgres: %w", err)
	}

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return "", fmt.Errorf("no se pudo obtener el DSN del contenedor: %w", err)
	}
	return dsn, nil
}

func applyMigrations(dsn string) error {
	src, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("no se pudieron leer las migraciones embebidas: %w", err)
	}

	// El driver pgx/v5 de golang-migrate se registra con el esquema pgx5://.
	migrateURL := dsn
	for _, prefix := range []string{"postgres://", "postgresql://"} {
		if strings.HasPrefix(migrateURL, prefix) {
			migrateURL = "pgx5://" + strings.TrimPrefix(migrateURL, prefix)
			break
		}
	}

	m, err := migrate.NewWithSourceInstance("iofs", src, migrateURL)
	if err != nil {
		return fmt.Errorf("no se pudo inicializar golang-migrate: %w", err)
	}
	defer m.Close()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("fallaron las migraciones: %w", err)
	}
	return nil
}
