// Package db 는 SQL 파일을 실행 파일 안에 넣는다(go:embed). 이미지에 SQL 파일을 따로 복사하지 않아도 된다.
package db

import "embed"

// Migrations 는 goose 마이그레이션이다. 00001~00040 은 Flyway V1~V40 을 그대로 옮긴 것이다.
//
//go:embed migrations/*.sql
var Migrations embed.FS
