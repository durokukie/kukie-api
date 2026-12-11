# DB 스키마: Flyway → goose 넘겨받기

## 지금 상태

- `db/migrations/00001_…sql` ~ `00040_…sql` 은 kukie-server 의 Flyway `V1__…` ~ `V40__…` 본문을 **그대로** 옮긴 것이다.
  맨 위에 원래 파일 이름을 적고 `-- +goose Up` · `StatementBegin` · `StatementEnd` 표시만 붙였다.
  (Flyway 파일 중에는 끝에 `;` 가 없는 것이 있어, 파일 하나를 문장 하나로 통째로 보낸다.)
- 파일 이름의 숫자는 0 으로 채웠다(`00001`). sqlc 가 이 폴더를 이름 순서로 읽어 스키마를 만들기 때문이다 (`V10` 이 `V2` 보다 먼저 읽히면 안 된다).
- sqlc 는 이 폴더를 스키마로 읽는다 (`sqlc.yaml`). 따로 `schema.sql` 을 두지 않는다.

## goose 가 넘겨받는 방법 (`cmd/migrate`, `internal/migrate`)

`migrate` 를 돌리면 먼저 DB 를 본다.

| DB 상태 | 하는 일 |
| -- | -- |
| `goose_db_version` 이 있다 | 이미 goose 가 맡고 있다. 남은 파일만 돌린다 |
| 둘 다 없다 (빈 DB) | 00001 부터 다 돌린다 |
| `flyway_schema_history` 만 있고 마지막 버전(`migrate.FlywayLastVersion`, 지금 40)까지 성공 | `goose_db_version` 을 만들고 0~마지막 버전을 "적용됨"으로 적는다(한 트랜잭션). 그다음 그 뒤 버전부터 돌린다 |
| Flyway 가 마지막 버전보다 낮거나 높다, 실패한 줄이 있다 | 멈추고 오류를 낸다. 아무것도 바꾸지 않는다 |

`flyway_schema_history` 는 지우지 않는다. Kotlin 서버로 되돌아갈 길을 남긴다.

`internal/migrate/migrate_test.go` 가 세 경우(빈 DB, 마지막 버전까지 올린 Flyway DB, 하나 덜 올린 Flyway DB)를 진짜 Postgres 컨테이너로 확인한다.
Flyway DB 에서 옮긴 파일을 다시 돌렸다면 `create table tbl_user` 가 실패하므로, 테스트가 통과하면 다시 돌리지 않은 것이다.

## 나란히 띄우는 동안의 규칙 (갈아 끼우기 전)

- **스키마의 주인은 Kotlin 서버의 Flyway 다.** 같은 DB 를 보는 환경(dev 나란히 띄우기)에서는 `migrate` 를 돌리지 않는다.
  서버(`cmd/server`)는 시작할 때 마이그레이션을 하지 않는다.
- Kotlin 쪽에 `V40__…` 이 생기면: 그 파일을 `00040_….sql` 로 같은 방식으로 옮기고 `migrate.FlywayLastVersion` 을 40 으로 올린다.
- Go 쪽에서만 필요한 스키마 변경은 갈아 끼우기 전까지 만들지 않는다 (만들면 Kotlin 의 `ddl-auto: validate` 가 깨질 수 있다).

## 갈아 끼울 때

1. Kotlin 서버를 내리고 Flyway 이력이 V(마지막) 까지 성공인지 본다.
2. `migrate` 를 한 번 돌린다 → goose 가 넘겨받는다.
3. 그 뒤로 새 스키마 변경은 `db/migrations/000NN_….sql` (goose) 로만 만든다.
