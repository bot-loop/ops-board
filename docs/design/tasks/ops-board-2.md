# 엔드포인트별 시간대 DDSketch 누적과 내보내기

- 이슈: bot-loop/ops-board#2. 읽는 쪽: bot-loop/ontology#19, 뒤 작업: bot-loop/ops-board#3
- 만드는 것: OTLP JSON span을 받아 시간 창별 DDSketch를 SQLite에 누적하는 `sketch` 패키지, 닫힌 창을 JSON Lines로 내는 `export` 패키지

## 목표

- 서버 span을 `(시간 창, 서비스, 메서드, 라우트 템플릿)` 키로 모아 p50·p99·요청 수·오류 수를 냄
- 하루·한 주 분위수는 스케치 병합으로 구함. 시간별 p50의 평균은 쓰지 않음
- 원시 경로가 키가 되는 것을 거부하고, 창마다 키 수를 제한함
- 자료가 없는 시간과 버린 span 수를 내보내기에 드러냄
- ontology 수집기가 테스트 입력으로 쓸 골든 파일을 고정함

## 범위 밖

- 후보 규칙, 최소 표본 수, 업무 시간대, `slow_hours_14d`의 문턱값: ops-board#3
- 수집 멈춤 알림: ops-board#12. 이 작업은 판단 재료인 `received_spans`까지만 냄
- `cmd/opsboard` 명령과 실행 주기. 이 작업은 라이브러리만 만듦
- Tempo HTTP 조회. 받아 둔 응답을 읽는 것은 범위 안
- 파일을 ontology로 옮기는 방법. 형식은 전송 방법에 의존하지 않음
  - 뒤에 공유 볼륨으로 정함(ops-board#24). `opsboard collect`와 파일 권한은 `docs/design/v0.1.md`의 #24 절
- gRPC·메시징 span. `http.route`가 없어 `no_route`로 셈

## 정한 값

| 항목 | 값 | 이유 |
|---|---|---|
| 상대 오차 | 0.01 | 300ms 기준에서 오차 3ms. 저장 크기는 아래 측정 참고 |
| 스케치 생성 | `ddsketch.LogUnboundedDenseDDSketch` | 구간을 접지 않아 낮은 분위수도 오차 보장이 남음. span 길이는 64비트 나노초라 구간 수가 유한함 |
| 단위 | ms(`float64(end-start)/1e6`) | 규칙 기준이 ms |
| 시간 창 | UTC 1시간 `[시작, 끝)` | 현지 업무 시간은 읽을 때 변환 |
| 창 배정 | span 종료 시각 | 오래 걸린 요청도 끝난 창에 바로 들어가 늦게 도착하는 창이 줄어듦 |
| 창당 키 상한 | 2,000 | [가정] 상한 전체 저장량은 아래 계산 |
| 창당 서비스별 키 상한 | 300 | [가정] 한 서비스의 잘못된 계측이 다른 서비스의 자리를 다 쓰는 것을 막음 |
| 보관 기간 | 35일 | 14일 규칙과 주 단위 비교를 덮음 |
| 미래 시각 허용 | 5분 | [가정] 서버 간 시계 차이 |
| 창 닫힘 유예 | 5분 | 신선도 목표가 창 끝에서 10분이라 절반을 씀 |
| 문서 한 줄 상한 | 32 MiB | 줄 하나가 메모리를 다 쓰는 것을 막음 |

- 측정(시제품, sketches-go v1.4.8, 오차 0.01): 로그 정규 분포 표본 1,000건이 468바이트, 10만 건이 809바이트. 1ns부터 약 317년까지 전 범위를 채우면 4,376바이트
- 상한까지 찼을 때 행 수는 840시간 × 2,000 = 168만. 행당 809바이트면 스케치만 약 1.4GB
- 위 값은 `sketch.Config`로 바꿀 수 있음. 상대 오차만은 저장소를 만든 뒤 못 바꿈

## 입력

- 파일은 한 줄에 JSON 문서 하나. 줄바꿈으로 구분하고 빈 줄은 건너뜀. 마지막 줄은 줄바꿈이 없어도 됨
  - Collector file exporter의 기본 출력(`format: json`, 압축·`encoding` 없음)과 같음: <https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/exporter/fileexporter/README.md>
  - 여러 줄로 펼친 JSON과 zstd 압축은 받지 않음
- 받는 문서 모양

| 최상위 키 | 처리 |
|---|---|
| `resourceSpans` | OTLP JSON |
| `trace.resourceSpans` | Tempo `GET /api/v2/traces/<id>` 응답 |
| 키가 하나도 없는 `{}` | 빈 요청으로 보고 0건 처리 |
| `resourceSpans`의 값이 `null`(`trace.resourceSpans` 포함) | 필드가 없는 것과 같은 빈 요청. 0건 처리(<https://protobuf.dev/programming-guides/json/>) |
| `resourceSpans` 배열 안의 `null`, `{"trace": null}`, `{"trace": {}}` | `ErrBadDocument` |
| 그 밖(`batches`, `resourceMetrics`, 배열 등) | `ErrBadDocument` |

- OTLP JSON 규격(<https://github.com/open-telemetry/opentelemetry-proto/blob/main/docs/specification.md#json-protobuf-encoding>)에서 지킬 것
  - 64비트 정수는 문자열과 숫자를 모두 받음. `float64`를 거치지 않고 읽음(나노초 시각이 53비트를 넘음)
  - 모르는 필드는 무시
  - `kind`는 정수 `2`. Tempo가 protobuf JSON 기본 형식으로 내는 `"SPAN_KIND_SERVER"`도 받음. 상태 코드 `2`와 `"STATUS_CODE_ERROR"`도 같음
  - `traceId`, `spanId`는 해석하지 않는 문자열. OTLP는 16진수, Tempo는 base64라 두 출처의 같은 span은 서로 다른 ID로 보임
- 쓰는 속성

| 값 | 읽는 곳 | 없을 때 |
|---|---|---|
| 서비스 | resource `service.name` | `no_service`로 거부 |
| 라우트 | span `http.route` | `no_route`로 거부. `url.path`, `http.target`, span 이름으로 채우지 않음 |
| 메서드 | `http.request.method`, 없으면 `http.method` | `no_method`로 거부 |
| 상태 코드 | `http.response.status_code`, 없으면 `http.status_code` | 오류 판정에서 span 상태만 봄 |

- 옛 이름 `http.method`, `http.status_code`는 폐기 표시가 붙었지만 옛 계측이 내므로 받음: <https://github.com/open-telemetry/semantic-conventions/blob/main/docs/registry/http/README.md>
- 메서드는 `GET HEAD POST PUT DELETE CONNECT OPTIONS TRACE PATCH QUERY`만 그대로 두고 나머지는 `_OTHER`로 바꿈. 대소문자를 구분함: <https://github.com/open-telemetry/semantic-conventions/blob/main/docs/http/http-spans.md>
- 서비스 이름은 1~128바이트. 잘못된 UTF-8, U+FFFD, 제어 문자가 있으면 `no_service`
- 같은 속성 키가 둘이면 앞의 것. 문자열 자리에 다른 타입이 오면 없는 것으로 봄
- 오류 요청: 상태 코드 500 이상이거나 span 상태가 ERROR

## `sketch` 공개 인터페이스

```go
package sketch

type Config struct {
	RelativeAccuracy  float64       // 0보다 크고 1보다 작음
	MaxKeysPerWindow  int           // 1 이상
	MaxKeysPerService int           // 1 이상, MaxKeysPerWindow 이하
	Retention         time.Duration // 1시간 이상
	FutureSkew        time.Duration // 0 이상
	MaxDocumentBytes  int           // 1 이상
}

func DefaultConfig() Config // 「정한 값」 표

// Open은 파일이 없으면 만들고, 있으면 스키마 버전과 상대 오차를 대조한다.
func Open(ctx context.Context, path string, cfg Config) (*Store, error)
func (s *Store) Close() error

// IngestOTLP는 r 전체를 트랜잭션 하나로 넣는다. 오류면 아무것도 저장하지 않고 빈 Report를 돌려준다.
func (s *Store) IngestOTLP(ctx context.Context, r io.Reader, now time.Time) (Report, error)

// Snapshot은 창 통계와 키별 집계를 같은 읽기 트랜잭션에서 읽는다.
func (s *Store) Snapshot(ctx context.Context, from, to time.Time) (Snapshot, error)

// Merged는 [from, to)의 창을 키마다 하나로 병합한다. 일·주 단위와 업무 시간대에 쓴다.
func (s *Store) Merged(ctx context.Context, from, to time.Time) ([]Aggregate, error)

// Prune은 보관 기간이 지난 창과 문서 기록을 지우고 지운 endpoint_window 행 수를 돌려준다.
func (s *Store) Prune(ctx context.Context, now time.Time) (int64, error)

// CheckRoute는 라우트 템플릿이 아니면 ErrRawRoute를 돌려준다. 오류 문구에 입력값을 넣지 않는다.
func CheckRoute(route string) error

// DayRange와 WeekRange는 t가 속한 loc 기준 하루와 ISO 주(월요일 시작)를 UTC로 돌려준다.
func DayRange(t time.Time, loc *time.Location) (from, to time.Time, err error)
func WeekRange(t time.Time, loc *time.Location) (from, to time.Time, err error)

type Key struct{ Service, Method, Route string }

type Aggregate struct {
	Key
	Requests, Errors int64
	P50, P99         float64 // ms, 반올림 전
	Hours            int     // 이 키의 자료가 있는 창 수
}

type Window struct {
	Aggregate           // Hours는 1
	Start     time.Time // UTC. 끝은 Start+1시간
	Revision  int64
}

type WindowStats struct {
	Start                                            time.Time
	Received, Accepted                               int64
	NoService, NoRoute, RawRoute, NoMethod, KeyLimit int64
}

type Snapshot struct {
	RelativeAccuracy float64
	Stats            []WindowStats // 범위의 모든 시간. 자료가 없는 시간은 0으로 채운 행
	Windows          []Window      // 시작, 서비스, 메서드, 라우트의 바이트 순서
}

type Report struct {
	Documents, DuplicateDocuments                    int64
	Spans                                            int64 // 새 문서에서 읽은 span
	NotServer, DuplicateSpans                        int64
	BadTime, TooOld, TooNew                          int64
	NoService, NoRoute, RawRoute, NoMethod, KeyLimit int64
	Accepted                                         int64
	EmptyDocuments                                   int64 // span이 하나도 없는 새 문서
}
```

- `Report`에서 `Spans`는 `NotServer`부터 `Accepted`까지의 합과 같음
- `Merged`의 순서는 서비스, 메서드, 라우트의 바이트 순서. 자료가 없는 키는 결과에 없음
- `from`, `to`는 정시여야 하고 `from < to`. 범위는 최대 35일(840시간)
- `*Store`는 여러 고루틴에서 써도 됨

### 분위수 정의

- sketches-go를 따름: 정렬한 표본에서 0부터 센 `floor(q × (n-1))`번째 값의 근삿값. 보간하지 않음
- 테스트 기대값도 같은 정의로 계산하고 `|추정-실제| ≤ 0.01 × 실제`로 비교(부동소수 여유 1e-9)
- 표본이 적으면 p99가 최댓값보다 한참 낮음. 표본 100·200·900ms의 p99는 900ms가 아닌 200ms 자리. 읽는 쪽은 `request_count`를 함께 봄
- 근거: <https://github.com/DataDog/sketches-go/blob/v1.4.8/ddsketch/ddsketch.go>

### span 하나의 판정 순서

앞에서 걸리면 뒤를 보지 않고 해당 칸 하나만 올림.

1. `kind`가 SERVER가 아님 → `NotServer`
2. 같은 `IngestOTLP` 호출에서 이미 본 `(traceId, spanId)` → `DuplicateSpans`. 둘 중 하나라도 비어 있으면 중복 검사를 건너뜀
3. 시작·종료가 0이거나 `int64` 범위를 넘거나 종료 < 시작 → `BadTime`
4. 종료 < `now - Retention` → `TooOld`, 종료 > `now + FutureSkew` → `TooNew`
5. 여기서 시간 창이 정해짐. 창의 `Received`를 올림
6. 서비스 → 라우트 유무 → `CheckRoute` → 메서드 순서로 검사
7. 키 수 상한 → `KeyLimit`, 통과하면 `Accepted`

- 1~4에서 버린 span은 창에 넣을 수 없어 `Report`에만 남음. 5 뒤로는 `window_stats`에도 저장

### 키 수 상한

- 세는 대상: 한 창에 저장된 서로 다른 `(서비스, 메서드, 라우트)`. 이번 호출이 넣을 키와 DB에 이미 있는 키를 합쳐 셈
- 상한에 닿은 뒤 처음 보는 키의 span은 버리고 `KeyLimit`에 셈. 이미 있는 키는 계속 누적
- 서비스별 상한과 창 전체 상한 중 하나라도 넘으면 버림
- 자리는 입력에 나온 순서대로 배정. Go map 순회 순서에 맡기지 않음
- 넘친 키를 「기타」로 합치지 않음. 섞인 p50은 어느 엔드포인트도 가리키지 못함
- 오류로 끝내지 않음. 상한에 걸렸다고 멀쩡한 엔드포인트의 수집까지 멈추면 손해가 더 큼. 넘친 수는 `Report`와 내보내기 머리글에 남음

### 원시 경로 거부

`http.route`에도 계측 실수로 실제 경로가 들어올 수 있어 값을 검사함. 하나라도 걸리면 `ErrRawRoute`.

1. 빈 문자열, 200바이트 초과, 잘못된 UTF-8, U+FFFD, 공백·제어 문자
2. 괄호 `{}` `<>` `[]` `()`의 짝이 안 맞음. 바깥 괄호 한 쌍을 자리표시자 하나로 보고, 그 안의 `/`는 구분자로 보지 않음
   - `{}` `<>` `[]`: 안쪽이 `$` 하나이거나, `.` `*` `+` `$`가 0개 이상 온 뒤 `[A-Za-z_][A-Za-z0-9_-]*` 꼴 이름. 이름이 ID 모양이면 거부. 이름 뒤에는 아래만 허용
     - 끝, 또는 `?` `*` `+` `...` 중 하나로 끝
     - `:` 뒤 제약식. 제약식이 원시 값이면 거부
     - `=` 뒤 기본값이나 하위 패턴. `/`로 나눈 조각 하나라도 원시 값이면 거부
   - `<>`만 인자를 받는 Werkzeug(Flask) 기본 변환기 표기 `변환기(인자):이름`도 허용(#47). 인자는 `,`로 나누고 하나라도 아래 꼴이 아니거나 값이 원시 값이면 거부. 이름이 ID 모양이면 거부
     - `string`, `default`: `minlength=` `maxlength=` `length=` 뒤 숫자
     - `int`: `fixed_digits=` `min=` `max=` 뒤 정수, `signed=True|False`
     - `float`: `min=` `max=` 뒤 정수나 소수, `signed=True|False`
     - `any`: `[A-Za-z0-9_.-]+` 낱말
   - `()`: `?P<이름>`, `?<이름>`, `.:이름`, `/:이름` 뒤에 나머지. 이름이 ID 모양이거나 나머지가 원시 값이면 거부
   - 원시 값: 영문자, 숫자, `_` `.` `@` `-`로만 된 낱말이면서 `@`를 품거나 ID 모양인 것. 숫자만 세 자리 이하는 `{page=1}` 같은 기본값이라 뺌. 정규식이나 `min(2000)` 같은 함수 꼴은 낱말이 아니라서 숫자를 품어도 통과
3. 괄호를 자리표시자 표시(제어 문자 하나)로 바꾸고 `/`로 나눈 조각마다 검사
   - 조각이 `:`로 시작하거나 `.:`, `-:`를 품으면 `:이름`(뒤에 `?` `*` `+` 하나 허용)을 자리표시자로 바꿈. 이름이 ID 모양이면 거부
   - `*`, `**`, `*이름`은 자리표시자
   - 남은 조각이 `:`로 시작하거나 `?` `#` `%` `@` `=` `&` `;` `"` `'`가 있으면 거부
   - 남은 조각이 ID 모양이면 거부
4. ID 모양: 숫자만 있음, 숫자 4개 이상 연속, UUID, 또는 영문자·숫자가 아닌 글자로 나눈 토막이 「숫자를 품은 12자 이상 16진수」이거나 「글자와 숫자가 섞인 16바이트 이상」

| 통과 | 거부 |
|---|---|
| `/`, `/orders/{id}`, `/users/:userID?` | 빈 문자열, `/orders/12345`, `/orders/7` |
| `my-controller/my-action/{id?}`, `/uploads/:document_id` | `/orders/3f2a9c1e-7b44-4c55-9d11-0a1b2c3d4e5f`와 같은 값을 `{}`로 감싼 것 |
| `articles/<int:year>/`, `^articles/(?P<year>[0-9]{4})/$` | `/o/507f1f77bcf86cd799439011`, `/commit/0a1b2c3d4e5f` |
| `/static/*filepath`, `/files/{path...}`, `/{**slug}`, `/{$}` | `/o/01ARZ3NDEKTSV4RRFFQ69G5FAV`, `/o/order-12345` |
| `/orders/:id(.:format)`, `/flights/:from-:to` | `/reports/2026-12-21`, `/404` |
| `/posts/[id]`, `/docs/[...slug]` | `/search?q=a`, `/a%20b`, `/u/a@example.com`, `http://h/x?a` |
| `{controller=Home}/{action=Index}/{id?}`, `/v1/{name=projects/*}:cancel` | `/Products(5)`, `/o/{id`, `/x/{12}`, `/x/:12` |
| `/oauth2/callback`, `/api/v2/sha256/{digest}`, `/a/{id:[0-9]{4}}` | `GET /items/{id}`, 제어 문자 포함, 201바이트 경로 |
| `/x/{$}`, `/x/{$id}`, `/x/{page=1}` | `/x/{$98765432}`, `/x/{id=98765432}` |
| `/x/{id:int}`, `/x/{id:min(2000)}`, `/x/{id:range(1000,9999)}`, `/x/{id:[0-9]{4}}` | `/x/{id:98765432}`, `/x/{id:a@b.com}`, `/x/<int:98765432>` |
| `/v1/{name=projects/*/locations/*}` | `/x/{name=orders/98765432}`, `/x/{id/98765432}`, `/x/{id/abc}` |
| `/o/:id(.:format)`, `/a(/:id)` | `/x/(?P<id>98765432)`, `/x/(.:98765432)` |
| `/x/[...slug]`, `/x/{file}.{ext}`, `/x/<path:rest>` | `/x/[id/98765432]`, `/x/{id@a.com}` |
| `/u/<string(length=2):lang>`, `/u/<int(min=1):id>`, `/u/<any(a,b):x>` | `/u/<int(min=98765432):id>`, `/u/<any(a@b.com):x>`, `/u/<order(min=1):id>` |

- 위 표는 `sketch/route_test.go`로 판정을 확인함
- 거부한 라우트 값은 로그·오류·DB에 남기지 않음. 원시 경로에 이메일이나 주문 번호가 섞일 수 있음
- 한계
  - `/users/alice`처럼 ID 모양이 아닌 원시 경로는 통과함. 이 경우를 키 수 상한이 막음
  - `/404`, `/reports/2026/summary` 같은 고정 경로도 거부됨. `rejected_raw_route`가 늘어난 것으로 알 수 있음
  - 괄호 안의 원시 값은 제약식·기본값·나머지가 낱말 하나일 때만 걸림. `{id:98765432?}`, `{id:int=98765432}`, `(/:id/98765432)`처럼 다른 글자가 섞이면 통과함
  - 변환기 인자는 위에 적은 꼴만 받음. 공백(`any(a, b)`), 따옴표 항목(`any("a,b")`), 위치 인자(`int(4)`), 직접 만든 변환기의 인자는 거부. 네 자리 이상 숫자를 품은 값(`int(max=9999)`)도 원시 값으로 보고 거부

### 중복 입력

- 문서 줄 바이트(줄 끝 `\n`, `\r\n` 제외)의 SHA-256을 `ingested_document`에 저장. 이미 있으면 그 줄은 `DuplicateDocuments`로 세고 건너뜀
- 같은 파일을 다시 넣거나, 뒤에 줄이 더 붙은 파일을 다시 넣어도 앞줄이 두 번 세어지지 않음
- 다른 문서에 같은 span이 들어 있으면 호출이 다를 때 두 번 셈. OTLP도 재전송 중복이 생길 수 있다고 적음: <https://github.com/open-telemetry/opentelemetry-proto/blob/main/docs/specification.md#duplicate-data>
- `Prune`은 `ingested_at < now - Retention - FutureSkew`인 문서 기록만 지움. 그런 문서의 span은 종료 시각이 `TooOld`라 다시 넣어도 저장되지 않음
- `Retention`을 늘리면 위 성질이 깨짐. 늘린 직후에는 옛 파일을 다시 넣지 않음

## 저장 형식(SQLite)

- 드라이버 `modernc.org/sqlite` v1.64.0(cgo 없음, bot-record와 같은 버전)
- DSN은 `net/url`로 만듦(경로의 `?`, `%` 이스케이프): `_pragma=busy_timeout(5000)`, `_pragma=journal_mode(WAL)`, `_pragma=synchronous(FULL)`, `_txlock=immediate`. `SetMaxOpenConns(1)`
- 새 파일 권한은 `0600`. 상위 디렉터리는 만들지 않음
- WAL은 네트워크 파일 시스템에서 동작하지 않음(<https://www.sqlite.org/wal.html>). 로컬 디스크나 단일 노드 볼륨에 둠
- 스키마 버전은 `PRAGMA user_version`. 지금 값은 2이고 캐시 표를 더한 단계가 2임(#6). 표 생성, `meta` 행 삽입, 버전 기록을 한 트랜잭션에서 함
- 1인 파일은 열 때 2로 올림. 실패하면 롤백되어 1 그대로
- `user_version`이 0인데 표가 이미 있거나, 2보다 크면 `ErrSchemaVersion`

```sql
CREATE TABLE meta (
  id                INTEGER PRIMARY KEY CHECK (id = 1),
  relative_accuracy REAL    NOT NULL
) STRICT;

CREATE TABLE endpoint_window (
  window_start  INTEGER NOT NULL CHECK (window_start % 3600 = 0),
  service       TEXT    NOT NULL,
  method        TEXT    NOT NULL,
  route         TEXT    NOT NULL,
  request_count INTEGER NOT NULL CHECK (request_count > 0),
  error_count   INTEGER NOT NULL CHECK (error_count BETWEEN 0 AND request_count),
  revision      INTEGER NOT NULL CHECK (revision > 0),
  sketch        BLOB    NOT NULL,
  PRIMARY KEY (window_start, service, method, route)
) STRICT, WITHOUT ROWID;

CREATE TABLE window_stats (
  window_start INTEGER PRIMARY KEY CHECK (window_start % 3600 = 0),
  received     INTEGER NOT NULL DEFAULT 0,
  accepted     INTEGER NOT NULL DEFAULT 0,
  no_service   INTEGER NOT NULL DEFAULT 0,
  no_route     INTEGER NOT NULL DEFAULT 0,
  raw_route    INTEGER NOT NULL DEFAULT 0,
  no_method    INTEGER NOT NULL DEFAULT 0,
  key_limit    INTEGER NOT NULL DEFAULT 0,
  CHECK (received = accepted + no_service + no_route + raw_route + no_method + key_limit)
) STRICT;

CREATE TABLE ingested_document (
  sha256      BLOB    PRIMARY KEY CHECK (length(sha256) = 32),
  ingested_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX ingested_document_at ON ingested_document (ingested_at);
```

2단계(`sketch/schema_v2.sql`)가 더하는 표. 판정 규칙과 상한은 `docs/design/v0.1.md`의 #6 절.

```sql
CREATE TABLE cache_window (
  window_start INTEGER NOT NULL CHECK (window_start % 3600 = 0),
  service      TEXT    NOT NULL,
  key_prefix   TEXT    NOT NULL,
  hits         INTEGER NOT NULL CHECK (hits >= 0),
  misses       INTEGER NOT NULL CHECK (misses >= 0),
  hit_ns       INTEGER NOT NULL CHECK (hit_ns >= 0),
  miss_ns      INTEGER NOT NULL CHECK (miss_ns >= 0),
  PRIMARY KEY (window_start, service, key_prefix),
  CHECK (hits + misses > 0)
) STRICT, WITHOUT ROWID;

CREATE TABLE cache_stats (
  window_start INTEGER PRIMARY KEY CHECK (window_start % 3600 = 0),
  received     INTEGER NOT NULL,
  accepted     INTEGER NOT NULL,
  no_service   INTEGER NOT NULL,
  bad_prefix   INTEGER NOT NULL,
  no_hit       INTEGER NOT NULL,
  key_limit    INTEGER NOT NULL,
  CHECK (received = accepted + no_service + bad_prefix + no_hit + key_limit)
) STRICT;
```

- 시각은 유닉스 초(UTC)
- `sketch`는 `DDSketch.Encode(&b, false)`의 바이트. 매핑을 함께 넣어 읽을 때 상대 오차를 대조함. 바이트가 같은지는 비교하지 않음(누적 순서에 따라 달라질 수 있음)
- `revision`은 그 행을 바꾼 `IngestOTLP` 커밋 수. 첫 저장이 1. 늦게 온 span이 이미 내보낸 창을 바꿨는지 구분하는 값
- 읽을 때 `DecodeDDSketch(b, store.DenseStoreConstructor, nil)` 뒤 세 가지를 확인: 디코딩 오류 없음, 매핑이 설정과 같음, `GetCount()`가 `request_count`와 같음
  - 건수 대조가 꼭 필요함. 시제품에서 500건 스케치의 바이트를 중간에서 자르면 `DecodeDDSketch`가 오류 없이 104건이나 496건짜리 스케치를 돌려줌
- `Prune`이 지우는 창: `window_start + 3600 <= now - Retention`. 아직 받을 수 있는 span이 속한 창은 지우지 않음

## `export` 공개 인터페이스

```go
package export

const Schema = "ops-board.endpoint_window.v1"
const DefaultGrace = 5 * time.Minute

type Options struct {
	From, To time.Time     // 정시, [From, To)
	AsOf     time.Time     // 내보내는 시각. 창이 닫혔는지 판단하는 기준
	Grace    time.Duration // 0 이상. 0은 유예 없음
	Mode     fs.FileMode   // WriteFile만 씀. 0600, 0640, 0644. 0은 0600
}

type Summary struct {
	Rows, EmptyWindows int // EmptyWindows는 received_spans가 0인 창 수
}

// LastClosed는 asOf-grace를 정시로 내린 값이다. Options.To의 최댓값이다.
func LastClosed(asOf time.Time, grace time.Duration) time.Time

func Write(ctx context.Context, w io.Writer, s *sketch.Store, o Options) (Summary, error)

// WriteFile은 같은 디렉터리의 임시 파일에 쓰고 fsync한 뒤 이름을 바꾼다.
func WriteFile(ctx context.Context, path string, s *sketch.Store, o Options) (Summary, error)
```

- `To`가 `LastClosed`보다 늦으면 `ErrWindowOpen`. 범위를 몰래 줄이지 않음
- `WriteFile`이 실패하면 임시 파일을 지우고 기존 파일을 그대로 둠
- `WriteFile`은 임시 파일에 `Mode`를 `Chmod`한 뒤 이름을 바꿈. umask의 영향을 받지 않음. 전달 방법과 읽는 쪽 권한은 `docs/design/v0.1.md`의 #24 절

## 내보내기 형식 `ops-board.endpoint_window.v1`

- UTF-8 JSON Lines. 첫 줄은 머리글, 이어서 키·창마다 한 줄. 모든 줄이 `\n`으로 끝남
- 필드 순서는 아래 표 순서. HTML 이스케이프를 끔(`<int:id>`가 그대로 나옴)
- 시각은 초 단위 RFC 3339, 항상 `Z`

머리글:

| 필드 | 타입 | 뜻 |
|---|---|---|
| `type` | 문자열 | `header` |
| `schema` | 문자열 | `ops-board.endpoint_window.v1` |
| `as_of` | 시각 | `Options.AsOf`를 초 단위로 내림 |
| `from`, `to` | 시각 | 내보낸 범위 `[from, to)` |
| `relative_accuracy` | 숫자 | 스케치 상대 오차 |
| `count_basis` | 문자열 | `received_server_spans`. 받은 span을 센 값이고 샘플링 보정을 하지 않음 |
| `rows` | 정수 | 뒤에 오는 줄 수. 잘린 파일을 가려냄 |
| `windows` | 배열 | 범위의 모든 시간. 시작 시각 순 |

`windows` 원소:

| 필드 | 뜻 |
|---|---|
| `window_start`, `window_end` | 창의 시작과 끝 |
| `received_spans` | 창에 들어온 서버 span 수. 0이면 자료 없음이고 지연 0ms가 아님 |
| `accepted_spans` | 집계에 들어간 수 |
| `rejected_no_service`, `rejected_no_route`, `rejected_raw_route`, `rejected_no_method` | 거부 이유별 수 |
| `dropped_key_limit` | 키 수 상한으로 버린 수. 0보다 크면 그 창의 엔드포인트 목록이 완전하지 않음 |

창 줄:

| 필드 | 타입 | 뜻 |
|---|---|---|
| `type` | 문자열 | `window` |
| `service`, `method`, `route` | 문자열 | 키 |
| `window_start`, `window_end` | 시각 | 창의 시작과 끝 |
| `revision` | 정수 | 1 이상. 같은 창에서 큰 값이 최신 |
| `request_count` | 정수 | 1 이상 |
| `error_count` | 정수 | 0 이상 `request_count` 이하 |
| `p50_ms`, `p99_ms` | 숫자 | 소수 셋째 자리로 반올림(`math.Round(x*1000)/1000`) |

- 순서: `window_start`, `service`, `method`, `route`의 바이트 순서
- 요청이 없던 키는 줄을 만들지 않음. 0이나 `null`로 채운 줄도 없음
- 필드를 더하거나 뜻을 바꾸면 `v2`로 올림. ops-board와 ontology를 함께 고침

### 읽는 쪽(ontology#19)이 지킬 것

- 파일 전체를 거부하는 경우: 모르는 `schema`, 모르는 필드, `rows`와 실제 줄 수가 다름, 창 줄의 창이 머리글 `windows`에 없음, 같은 키·창이 두 번 나옴
- 객체 ID는 `endpoint:<service>/<method> <route>`(ontology `docs/design/domain-ontology.md`의 예시 `endpoint:api/GET /orders/{id}`)
- `source_version`은 `window_end`. 같은 창이 다시 오면 `revision`이 큰 쪽을 씀
- 줄이 없는 창을 `p50_ms_by_hour`에 0으로 넣지 않음. `received_spans`가 0인 창은 요청이 없었는지 수집이 멈췄는지 이 파일만으로 구분하지 못함
- 시간별 `p50_ms`를 평균 내 일 단위 값을 만들지 않음. 일 단위 값은 `sketch.Store.Merged`가 냄
- `error_rate`는 `error_count / request_count`. `req_per_h`는 샘플링하지 않은 서비스에서만 실제 요청 수와 같음

## 오류와 실패 때 동작

| 오류 | 언제 | 동작 |
|---|---|---|
| `sketch.ErrBadConfig` | `Config`가 범위 밖 | `Open` 실패, 파일을 만들지 않음 |
| `sketch.ErrSchemaVersion` | 모르는 `user_version` | `Open` 실패, 파일을 고치지 않음 |
| `sketch.ErrAccuracyMismatch` | 저장된 상대 오차가 `Config`와 다름 | `Open` 실패, 파일을 고치지 않음 |
| `sketch.ErrBadDocument` | JSON 문법 오류, 모르는 문서 모양 | 줄 번호를 붙여 반환, 전체 롤백 |
| `sketch.ErrDocumentTooLarge` | 한 줄이 `MaxDocumentBytes` 초과 | 줄 번호를 붙여 반환, 전체 롤백 |
| `sketch.ErrBadRange` | 정시가 아님, `from >= to`, 840시간 초과, 하루 경계가 UTC 정시가 아닌 시간대 | 계산하지 않고 반환 |
| `sketch.ErrCorruptSketch` | 디코딩 실패, 매핑 불일치, 건수 불일치 | 창 시작 시각을 붙여 반환. 그 행을 건너뛰지 않음. 수집 중이면 전체 롤백 |
| `sketch.ErrRawRoute` | `CheckRoute` 거부 | `IngestOTLP`는 오류로 끝내지 않고 `RawRoute`에 셈 |
| `export.ErrWindowOpen` | 닫히지 않은 창을 요청 | 한 바이트도 쓰지 않음 |
| `export.ErrBadOptions` | `Grace`가 음수, `AsOf`가 빈 값, `WriteFile`의 `Mode`가 허용 밖 | 한 바이트도 쓰지 않음 |
| 그 밖(읽기, 쓰기, SQLite 잠금 시간 초과, 디스크 부족, 취소) | - | 원래 오류를 `%w`로 감싸 반환, 롤백 |

- 모두 `errors.Is`로 판별 가능한 변수. 오류 문구에 문서 내용·라우트·서비스 이름을 넣지 않음
- 문서가 깨지면 파일 전체를 거부하고, 속성이 잘못된 span은 세고 넘어감. 앞의 것은 입력 경로의 고장이고 뒤의 것은 서비스 하나의 계측 문제라 처리를 나눔
- `export.Write`는 저장소를 다 읽고 검증한 뒤 쓰기 시작함. 쓰기 도중 실패하면 `rows`가 맞지 않아 읽는 쪽이 거부함

## 파일별 변경 목록

| 파일 | 내용 |
|---|---|
| `sketch/config.go` | `Config`, `DefaultConfig`, 검증 |
| `sketch/errors.go` | 오류 변수 |
| `sketch/route.go`, `sketch/route_test.go` | `CheckRoute` |
| `sketch/otlp.go`, `sketch/otlp_test.go` | 문서 해석, span 판정 |
| `sketch/schema.sql`, `sketch/store.go`, `sketch/store_test.go` | 스키마(`go:embed`), 열기, 누적, 조회, 병합, 정리 |
| `sketch/range.go`, `sketch/range_test.go` | `DayRange`, `WeekRange`, 범위 검사 |
| `export/export.go`, `export/export_test.go` | 형식과 쓰기 |
| `export/testdata/spans.jsonl` | 골든 입력(아래 그대로) |
| `export/testdata/endpoint-window.v1.golden.jsonl` | 골든 출력(아래 그대로). ontology가 복사해 씀 |
| `go.mod`, `go.sum` | `github.com/DataDog/sketches-go` v1.4.8, `modernc.org/sqlite` v1.64.0 |
| `README.md` | 폴더 표에서 `sketch/`를 `있음`으로 바꾸고 `export/`를 더함. 「확인한 것과 못 한 것」 갱신 |

- ontology 쪽 사본은 `collect/endpoint/testdata/`에 두고 가져온 ops-board 커밋 해시를 함께 적음

## 골든 파일

- 조건: `DefaultConfig()`, `now`와 `AsOf`가 `2026-12-21T04:10:00Z`, `From` 01:00, `To` 04:00, `Grace` 5분
- 입력에 든 경우: 정시에 끝난 span(01시 창에 들어감), 오류 응답, 원시 경로, 라우트 없음, CLIENT span, 자료 없는 02시 창
- 골든 출력을 자동으로 고치는 플래그를 두지 않음. ontology가 읽는 형식이라 사람이 PR에서 고침
- 시제품으로 만들었고 darwin/arm64와 darwin/amd64 출력이 바이트까지 같음

`export/testdata/endpoint-window.v1.golden.jsonl`(SHA-256 `e001741b4fb745788f33747ce0b41bc0f938430b412b5e795500283ec2cd076b`):

```json
{"type":"header","schema":"ops-board.endpoint_window.v1","as_of":"2026-12-21T04:10:00Z","from":"2026-12-21T01:00:00Z","to":"2026-12-21T04:00:00Z","relative_accuracy":0.01,"count_basis":"received_server_spans","rows":3,"windows":[{"window_start":"2026-12-21T01:00:00Z","window_end":"2026-12-21T02:00:00Z","received_spans":6,"accepted_spans":4,"rejected_no_service":0,"rejected_no_route":1,"rejected_raw_route":1,"rejected_no_method":0,"dropped_key_limit":0},{"window_start":"2026-12-21T02:00:00Z","window_end":"2026-12-21T03:00:00Z","received_spans":0,"accepted_spans":0,"rejected_no_service":0,"rejected_no_route":0,"rejected_raw_route":0,"rejected_no_method":0,"dropped_key_limit":0},{"window_start":"2026-12-21T03:00:00Z","window_end":"2026-12-21T04:00:00Z","received_spans":2,"accepted_spans":2,"rejected_no_service":0,"rejected_no_route":0,"rejected_raw_route":0,"rejected_no_method":0,"dropped_key_limit":0}]}
{"type":"window","service":"orders","method":"GET","route":"/orders/{id}","window_start":"2026-12-21T01:00:00Z","window_end":"2026-12-21T02:00:00Z","revision":1,"request_count":3,"error_count":1,"p50_ms":198.368,"p99_ms":198.368}
{"type":"window","service":"orders","method":"POST","route":"/orders","window_start":"2026-12-21T01:00:00Z","window_end":"2026-12-21T02:00:00Z","revision":1,"request_count":1,"error_count":0,"p50_ms":45.154,"p99_ms":45.154}
{"type":"window","service":"catalog","method":"GET","route":"/items/{id}","window_start":"2026-12-21T03:00:00Z","window_end":"2026-12-21T04:00:00Z","revision":1,"request_count":2,"error_count":0,"p50_ms":347.285,"p99_ms":347.285}
```

`export/testdata/spans.jsonl`(SHA-256 `905e26fb7fa013766cc3c203ce4a6d4aee13815fb3356152c1246c1d8f715d2d`):

```json
{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"orders"}}]},"scopeSpans":[{"spans":[{"traceId":"00000000000000000000000000000001","spanId":"0000000000000001","kind":2,"startTimeUnixNano":"1797814799900000000","endTimeUnixNano":"1797814800000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders/{id}"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]},{"traceId":"00000000000000000000000000000002","spanId":"0000000000000002","kind":2,"startTimeUnixNano":"1797815399800000000","endTimeUnixNano":"1797815400000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders/{id}"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]},{"traceId":"00000000000000000000000000000003","spanId":"0000000000000003","kind":2,"startTimeUnixNano":"1797815999100000000","endTimeUnixNano":"1797816000000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders/{id}"}},{"key":"http.response.status_code","value":{"intValue":"500"}}]},{"traceId":"00000000000000000000000000000004","spanId":"0000000000000004","kind":2,"startTimeUnixNano":"1797816099954500000","endTimeUnixNano":"1797816100000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"POST"}},{"key":"http.route","value":{"stringValue":"/orders"}},{"key":"http.response.status_code","value":{"intValue":"201"}}]},{"traceId":"00000000000000000000000000000005","spanId":"0000000000000005","kind":2,"startTimeUnixNano":"1797816199880000000","endTimeUnixNano":"1797816200000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/orders/12345"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]},{"traceId":"00000000000000000000000000000006","spanId":"0000000000000006","kind":2,"startTimeUnixNano":"1797816299997000000","endTimeUnixNano":"1797816300000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.response.status_code","value":{"intValue":"404"}}]},{"traceId":"00000000000000000000000000000007","spanId":"0000000000000007","kind":3,"startTimeUnixNano":"1797816399920000000","endTimeUnixNano":"1797816400000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]}]}]}]}
{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"catalog"}}]},"scopeSpans":[{"spans":[{"traceId":"00000000000000000000000000000008","spanId":"0000000000000008","kind":2,"startTimeUnixNano":"1797821999650000000","endTimeUnixNano":"1797822000000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/items/{id}"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]},{"traceId":"00000000000000000000000000000009","spanId":"0000000000000009","kind":2,"startTimeUnixNano":"1797823799580000000","endTimeUnixNano":"1797823800000000000","attributes":[{"key":"http.request.method","value":{"stringValue":"GET"}},{"key":"http.route","value":{"stringValue":"/items/{id}"}},{"key":"http.response.status_code","value":{"intValue":"200"}}]}]}]}]}
```

## 테스트

안전장치마다 그 코드를 빼면 실패해야 하는 테스트:

| 안전장치 | 테스트 | 단언 |
|---|---|---|
| 키 수 상한 | `TestIngestKeyLimitPerWindow` | 상한 3에 키 5개를 넣으면 행 3개, `KeyLimit` 2, 남은 키는 입력 순서로 앞 3개 |
| 키 수 상한 | `TestIngestKeyLimitPerService` | 서비스 상한 2에서 한 서비스가 넘쳐도 다른 서비스 키는 저장됨 |
| 키 수 상한 | `TestIngestKeyLimitAcrossCalls` | 호출을 둘로 나눠도 DB의 키를 합쳐 셈 |
| 키 수 상한 | `TestIngestKeyLimitKeepsExistingKeys` | 상한에 닿은 뒤에도 기존 키의 `Requests`가 늘어남 |
| 원시 경로 거부 | `TestCheckRouteRejectsRawPaths` | 위 표의 거부 칸 전부 |
| 원시 경로 거부 | `TestIngestRejectsRawRoute` | 행이 없고 `RawRoute`가 오름. DB 파일과 오류 문구에 그 경로가 없음 |
| 원시 경로 거부 | `TestIngestDoesNotFallBackToPath` | `url.path`, `http.target`, span 이름만 있으면 `NoRoute`이고 행이 없음 |
| 중복 입력 | `TestIngestSameDocumentTwice` | 두 번째 호출 뒤 `Requests`와 `Revision`이 그대로 |
| 중복 입력 | `TestPruneKeepsDuplicateGuard` | 정리 뒤 같은 문서를 다시 넣어도 행이 생기지 않음 |
| 건수 대조 | `TestSnapshotRejectsTruncatedSketch` | BLOB을 뒤에서 3바이트 자르면 `ErrCorruptSketch` |
| 롤백 | `TestIngestRollsBackOnBadLine` | 둘째 줄이 깨지면 첫 줄도 저장되지 않고, 고친 파일을 다시 넣으면 모두 저장됨 |
| 열린 창 거부 | `TestWriteRejectsOpenWindow` | `To`가 `LastClosed`보다 1시간 늦으면 `ErrWindowOpen`, 출력 0바이트 |
| 자료 없는 창 표시 | `TestWriteMarksEmptyWindows` | 02시 창이 `received_spans` 0으로 머리글에 있고 창 줄은 없음 |

그 밖의 테스트:

| 테스트 | 단언 |
|---|---|
| `TestQuantilesWithinRelativeAccuracy` | 1~1,000ms span 1,000개를 섞어 넣고 p50은 500, p99는 990에서 1% 안 |
| `TestMergedMatchesSingleSketch` | 여러 창에 나눠 넣은 표본의 `Merged`가 한 창에 모두 넣은 결과와 p50·p99·건수가 같음 |
| `TestMergedIsNotAverageOfHourlyP50` | 1번 창 10ms 99건, 2번 창 1,000ms 1건의 p50이 10ms의 1% 안 |
| `TestCheckRouteAcceptsTemplates` | 위 표의 통과 칸 전부 |
| `TestIngestAssignsWindowByEndTime` | 정시에 끝난 span은 다음 창, 1ns 전은 앞 창 |
| `TestIngestRejectsBadTimes` | 종료 < 시작, 0, 보관 기간 전, 5분 넘는 미래가 각각 자기 칸에 셈 |
| `TestIngestAcceptsTempoV2Document` | `trace.resourceSpans`, 문자열 `kind`를 읽음 |
| `TestIngestRejectsUnknownDocument` | `{"resourceMetrics":[]}`는 `ErrBadDocument`, `{}`는 성공 |
| `TestIngestRejectsOversizedLine` | 상한 + 1바이트에서 `ErrDocumentTooLarge` |
| `TestReportCountsAddUp` | 판정 칸의 합이 `Spans`와 같음 |
| `TestOpenRejectsMismatch` | 다른 상대 오차, 다른 `user_version` |
| `TestIngestConcurrentStores` | 같은 파일을 연 `Store` 둘이 동시에 넣어도 건수가 합과 같음 |
| `TestDayRangeAcrossDST` | `America/New_York` 2026-11-01은 25시간. `Asia/Kolkata`는 `ErrBadRange` |
| `TestGoldenExport` | `spans.jsonl`을 넣은 출력이 골든 파일과 바이트까지 같음 |
| `TestWriteFileKeepsOldFileOnError` | 실패하면 기존 파일 내용이 그대로이고 임시 파일이 없음 |

- 시각은 모두 인자로 넘김. 테스트와 제품 코드 안에서 `time.Now()`를 부르지 않음

## 검증 명령

```sh
go mod tidy
test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run ./...
go test -race ./sketch/... ./export/...
shasum -a 256 export/testdata/*.jsonl
```

- 안전장치 확인: 버린 작업 사본에서 키 수 상한 비교와 `CheckRoute` 호출을 하나씩 빼고 `go test ./sketch/... ./export/...`를 다시 돌려 위 표의 테스트가 실패하는지 봄

## 확인 못 하는 것

- [미확인] 실제 Collector·Tempo 출력으로 넣어 보기. 로컬 관측 스택(ops-board#1)이 아직 없음. 문서 모양은 공개 문서와 소스로만 확인함
- [미확인] 대상 서비스의 샘플링 설정. 균등 표본 추출이면 `request_count`가 실제보다 작고, 느린 요청만 남기는 tail 샘플링이면 p50도 실제보다 높게 나옴
- [미확인] 실제 엔드포인트 수. 키 수 상한 2,000과 300은 운영 자료로 다시 정함
- [미확인] 운영 부하에서의 수집 시간과 SQLite 쓰기 지연
- `cmd/opsboard`가 이 패키지를 부르는 작업은 실행 계획에 따로 없음. 명령을 만드는 작업이 정해져야 주기 실행이 됨
