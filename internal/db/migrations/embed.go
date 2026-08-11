// Package migrations expone los archivos .sql de golang-migrate como un
// io/fs embebido, para que los tests de integracion puedan aplicar el esquema
// sin depender del binario `migrate` instalado en la maquina.
//
// En produccion las migraciones se aplican con el CLI de golang-migrate
// (ver README), no al arrancar el servidor.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
