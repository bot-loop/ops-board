# ops-board

관측 데이터에서 이슈 후보와 공격 차단 제안을 만드는 저장소다.

- 알림은 조용하지만 항상 느린 엔드포인트를 규칙으로 찾는다
- 담당자가 확인할 알림만 남긴다
- 탐지와 알림은 봇이 하고, 이슈 생성·억제·차단은 사람이 결정한다

`bot-record` 4단계(관측 규칙 기반 이슈 후보)와 5단계(공격 차단 카드)를 구현한다. 설계 원본은 `bot-loop/bot-record`의 `areas/04-observability/README.md`, `areas/05-block/README.md`.

## 하는 일

- 엔드포인트(라우트 템플릿)마다 시간대별 DDSketch를 누적한다
- "최근 D일 중 N일 이상 업무 시간대 p50이 T ms 이상" 같은 규칙으로 후보를 내고, 지문(fingerprint)으로 중복 후보를 하나로 합친다
- 후보의 근거로 임계 경로 상위 span, 순차 호출 여부, 캐시 미스 비용을 붙인다
- 다중 윈도 번레이트(burn rate)로 호출 알림과 이슈 전환 알림을 분류한다
- 알림 반응 투표를 집계해 `mute_alert` 액션 제안을 낸다. 승인은 사람이, 실행은 bot-guard가 한다
- "이슈로 만들기", "차단" 제안을 `bot-approval`로 넘긴다. 차단은 2인 승인과 만료 시각이 필수다
- 수집이 멈추면 정상으로 간주하지 않고 알린다

## 하지 않는 일

- 이슈 생성, 알림 억제, IP 차단 실행. 봇은 제안만 낸다
- 원인 확정. 모델 출력은 원인 후보, 근거 링크, 확인한 것과 못 한 것으로 제한한다
- 개인 단위 성과 집계

## 폴더

| 경로 | 내용 | 상태 |
|---|---|---|
| `.github/workflows/ci.yml` | 이 저장소 CI | 있음 |
| `cmd/opsboard/` | 수집·규칙·보고 CLI와 읽기 전용 화면 | `burn`, `card`, `collect`, `collect-check`, `candidates`, `cache-cost`, `state`, `vote`, `propose mute`, `propose issue`, `propose block`, `log-errors`, `serve`, `report`, `block-report`만 있음 |
| `sketch/` | 엔드포인트별 시간대 DDSketch 누적 | 있음 |
| `export/` | 닫힌 시간 창의 JSON Lines 내보내기(`ops-board.endpoint_window.v1`) | 있음 |
| `rules/` | 늘 느린 곳, 번레이트, 투표, 차단 탐지 규칙 | 늘 느린 곳, 수집 멈춤, 번레이트, 음소거 제안, 로그 오류, 주간 보고, 이슈 목록, 차단 탐지, 주간 차단 보고만 있음 |
| `candidate/` | 후보 지문과 상태의 SQLite 저장 | 있음 |
| `alert/` | 알림 지문, 발생, 내보낸 기록, 투표, 음소거 기록의 SQLite 저장 | 있음 |
| `card/` | 알림 하나의 초동 카드(증거 다섯 항목) | 있음 |
| `score/` | 사람의 반응을 Score JSON Lines로 저장 | 있음 |
| `proposal/` | 승인받을 액션 제안 문서와 파일 제출 | `mute_alert`, `create_issue`, `block_ip` |
| `runrecord/` | 실행 한 번의 `record.Span` 생성, 검사, JSON Lines 저장 | 있음 |
| `weekly/` | 주간 보고의 전환율과 p50 개선량 계산 | 있음 |
| `blockreport/` | 차단 기록 파일 읽기와 주간 차단 보고 계산 | 있음 |
| `screen/` | 이슈 후보와 근거의 읽기 전용 HTTP 화면 | 있음 |
| `metrics/` | Prometheus 즉시·범위 조회와 식 만들기 | 있음 |
| `internal/backend/` | 관측 백엔드의 읽기 전용 HTTP 조회 | 있음 |
| `internal/otlp/` | OTLP JSON과 Tempo v2 trace 응답 해석 | 있음 |
| `internal/sqlitedb/` | SQLite 파일 열기, 스키마 올리기, 읽기 전용 열기 | 있음 |
| `internal/loopback/` | 서버 주소의 루프백 검사 | 있음 |
| `evidence/` | 표본 trace의 임계 경로, 순차 호출, 캐시 미스 비용 | 있음 |
| `logs/` | 운영 로그 오류의 템플릿, 알림 없이 난 것 고르기, 코드 대조 | 있음 |
| `block/` | 게이트웨이 접근 로그 해석, 클라이언트 IP 결정, 차단 제안 | 로그 해석, 클라이언트 IP, 5분 창 집계, 차단 대역 검사. 제안 문서는 `proposal/` |
| `local/` | OTel Collector·Tempo·Prometheus·Grafana compose, 데모 서비스, 부하 생성기, 합성 접근 로그 생성기 | 있음 |
| `docs/` | 설계 메모, 측정 결과 | 있음 |

## 권한 경계

원칙: 모델(LLM)을 호출하는 프로세스는 변경 권한 토큰을 갖지 않는다. 이슈 생성, 억제 설정 PR, IP 차단은 bot-approval 승인 → bot-guard 실행으로만 처리한다.

| 프로세스 | 모델 | 갖는 토큰 | 들어오는 신뢰할 수 없는 입력 |
|---|---|---|---|
| 수집·규칙 `opsboard` | 없음 | 관측 백엔드 읽기 자격 | trace 속성, 라우트 이름, 게이트웨이 접근 로그(공격자가 값을 정함) |
| 후보 설명 문장 | 있음 | 모델 API 키만 | 후보와 근거(공격자가 정한 문자열이 섞일 수 있음) |
| 읽기 전용 화면 | 없음 | 없음 | 위와 같음(출력 때 이스케이프) |
| 이슈 생성, 억제 PR, 차단 | 없음 | 없음. `record.ProposedAction` → bot-approval(차단은 2인) → bot-guard 실행기 | - |

- 접근 로그 해석은 Go 표준 라이브러리로 필드만 꺼낸다. 바이너리·자체 형식 해석기가 필요해지면 Rust로 bot-guard 쪽에 둔다

## 다른 저장소와 연결

- `bot-record`: 실행마다 `record.Span`을 남기고 봇 ID를 `reconcile` 기대 목록에 등록한다. 이슈 전환과 p50 개선량은 Score(`issue_created`, `p50_delta_ms`)로 남긴다
- `bot-approval`: 이슈 생성, 억제 PR, IP 차단을 `record.ProposedAction`으로 넘겨 승인받는다(차단은 2인)
- `bot-guard`: 승인된 이슈 생성, 억제 PR 열기, IP 차단을 실행하고 readback으로 확인하는 쪽

## 로컬 관측 스택

- 흐름: 데모 → Collector(OTLP HTTP) → `out/otel/spans.jsonl`, Tempo, span 지표 → Prometheus. Grafana는 Tempo와 Prometheus를 읽음
- 호스트 포트는 모두 `127.0.0.1`: Collector 20318, Tempo 20320, Prometheus 20090, Grafana 20300, 데모 20080
- 지연·순차 호출·캐시 미스는 `local/scenario.yaml`에서 정함. 미스는 엔드포인트의 요청 순번이 `miss_every`의 배수일 때

### trace 조회

스택을 띄움. `out/otel`은 기동 전에 있어야 하고 `LOCAL_UID`·`LOCAL_GID`가 그 소유자여야 함.

```sh
mkdir -p out/otel
export LOCAL_UID=$(id -u) LOCAL_GID=$(id -g)
docker compose -f local/compose.yaml up -d
curl -s http://127.0.0.1:20320/ready          # ready
```

다른 터미널 둘에서 데모와 부하 생성기를 차례로 실행.

```sh
go run ./local/demo --scenario local/scenario.yaml --addr 127.0.0.1:20080 --otlp http://127.0.0.1:20318
go run ./local/load --scenario local/scenario.yaml --target http://127.0.0.1:20080 --rps 5 --duration 60s
```

1분을 기다린 뒤 검색함. 방금 보낸 trace는 바로 검색되지 않음.

```sh
curl -s -G http://127.0.0.1:20320/api/search \
  --data-urlencode 'q={ kind = server && span.http.route = "/orders/{id}" && duration >= 300ms }' \
  -d start=$(($(date +%s)-3600)) -d end=$(date +%s)
curl -s http://127.0.0.1:20320/api/v2/traces/<traceID>   # 위 응답의 traceID
```

- Prometheus 지표 이름: `traces_span_metrics_calls_total`, `traces_span_metrics_duration_milliseconds_bucket`
- Grafana: <http://127.0.0.1:20300>의 Explore에서 Tempo, Prometheus를 고름

끝나면 데모를 Ctrl+C로 멈추고 스택을 지움. `out/`은 남음.

```sh
docker compose -f local/compose.yaml down -v
```

## 수집과 내보내기

입력은 위 「trace 조회」가 만든 `out/otel/spans.jsonl`. `collect`는 `--export-dir`을 만들지 않아 먼저 만듦.

```sh
mkdir -p out/export
go run ./cmd/opsboard collect --in out/otel --db out/sketch.db --export-dir out/export \
  --bot-version 0.1.0 --trigger human --data-scope internal
```

더 붙일 수 있는 인자와 기본값은 `--window 48h`, `--file-mode 0640`, `--keep 168h`. `--keep`은 `--window` 이상이어야 해서 첫 적재는 둘을 함께 늘림.

```sh
go run ./cmd/opsboard collect --in out/otel --db out/sketch.db --export-dir out/export \
  --bot-version 0.1.0 --trigger human --data-scope internal --window 336h --keep 336h
```

- `--in`의 `*.jsonl`을 모두 `sketch`에 넣고, 마지막으로 닫힌 창부터 `--window`만큼을 `endpoint-window.v1.<to>.jsonl`로 냄. 이미 넣은 문서는 건너뜀
- 쓰는 중인 마지막 줄(줄바꿈 없음)은 다음 실행에서 읽음
- 깨진 파일이 있으면 나머지는 넣고 내보내지 않음(종료 코드 1). stderr의 파일을 `--in` 밖으로 옮기고 다시 실행
- 내보낸 뒤 보관 기간(35일)이 지난 집계와 `--keep`이 지난 내보내기 파일을 지움
- 요약 JSON(`ops-board.collect.v1`)의 `files`는 읽은 순서. 회전 때문에 다시 나열하면 같은 파일이 한 번 더 들어감
- `files[].empty_documents`는 span이 하나도 없는 새 문서 수. `{}`와 `{"resourceSpans": null}`도 여기에 셈
- 읽는 쪽(bot-loop/ontology#19)은 이름순으로 마지막 `endpoint-window.v1.*.jsonl`을 읽음
- 계약은 `docs/design/v0.1.md`의 #24 절

### 읽는 쪽 계정

`sketch.db`와 `spans.jsonl`을 두는 `/var/lib/ops-board`는 수집 계정 소유로, `export/`는 읽는 그룹의 setgid 디렉터리로 만들고 읽는 쪽 계정을 그 그룹에 넣음.

```sh
sudo groupadd ops-board-read
sudo install -d -o <수집 계정> -g ops-board-read -m 0710 /var/lib/ops-board
sudo install -d -o <수집 계정> -g ops-board-read -m 2750 /var/lib/ops-board/export
sudo usermod -aG ops-board-read <읽는 계정>
```

- `/var/lib/ops-board`의 `0710`은 그룹 계정에 지나가기만 허용함. 목록은 볼 수 없음. `sketch.db`, `alerts.db`는 `0600`이라 수집 계정만 읽고 `spans.jsonl`(`0644`)은 그룹 계정이 이름으로 열 수 있음
- `propose`의 `--out-dir`을 이 아래에 두면 받는 쪽 계정도 `ops-board-read`에 넣어야 지나갈 수 있음
- cron 예의 `--in`인 `/var/lib/ops-board/otel`에 Collector가 쓰려면 Collector 계정도 이 그룹에 넣고 `otel/`을 그 계정 소유로 만듦

`propose`의 `--out-dir`과 `--out`을 두는 디렉터리도 같은 방식으로 만들고 받는 쪽 계정을 그 그룹에 넣음.

- 제안 문서와 첨부, 봇 실행의 `--out` 결과는 `0640`
- `vote`와 `state list`의 `--out` 결과는 사람 id가 들어갈 수 있어 `0600`
- 앞 버전이 `0600`으로 낸 제안 문서는 다시 쓰지 않음. `chmod 0640`, `chgrp`로 고침

### cron

매시 6분에 한 번 실행. 창 닫힘 유예 5분 뒤임.

```cron
6 * * * * /usr/local/bin/opsboard collect --in /var/lib/ops-board/otel --db /var/lib/ops-board/sketch.db --export-dir /var/lib/ops-board/export --spans-out /var/lib/ops-board/spans.jsonl --bot-version 0.1.0 --trigger schedule --data-scope internal >/dev/null
```

## 수집 멈춤 감지

```sh
go run ./cmd/opsboard collect-check --db out/sketch.db --rules rules/collect.yaml --alerts-db out/alerts.db \
  --bot-version 0.1.0 --trigger human --data-scope internal [--out out/collect-check.json]
```

| 코드 | 조건 |
|---|---|
| `collect_stopped` | 성공한 `collect`가 없거나 마지막 성공이 `max_run_age`보다 오래됨. 시간대와 무관 |
| `no_spans` | 위가 아니고, 마지막으로 닫힌 창 `quiet_hours`개가 모두 `expected` 안이며 받은 서버 span이 0 |

- 문턱값과 기대 요일·시간대는 `rules/collect.yaml`. 사람이 PR로 바꿈
- 출력의 `day`, `ok`, `problems`, `errors`는 bot-record `reconcile-daily -json`과 같은 이름과 타입. `notices`는 이번에 새로 낼 알림
- `problems[].calls`는 그날(UTC) 성공한 `collect` 수, `traces`는 그날 받은 서버 span 수. `reconcile-daily`의 `traces`(기록 저장소의 trace 수)와 뜻이 다름
- 종료 코드: 0 정상, 5 문제를 찾음(결과 JSON은 냄), 1 저장소 실패, 2 인자·규칙 파일 오류, 4 실행 기록·결과·알림 표시 저장 실패. `go run`은 0 아닌 코드를 1로 바꾸므로 구분하려면 빌드한 파일로 실행
- 같은 발생의 알림은 한 번. 결과를 쓰지 못하면 다음 실행에서 다시 냄
- `--db`는 없는 파일을 만들지 않음. `--alerts-db`는 없으면 만듦. `--db`, `--state-db`와 다른 파일이어야 함
- 배포 순서는 `collect` 먼저. 옛 저장소 파일은 처음 열 때 스키마가 올라가고, 다음 `collect` 성공 전까지는 `collect_stopped`
- 이 명령이 있는 기기나 예약기가 멈추면 이 명령도 돌지 않음. bot-record `reconcile-daily` 기대 목록에 `ops-board`를 등록해 다른 곳에서 봐야 함
- 공휴일처럼 기대 시간대에 요청이 없는 날은 `no_spans`로 나옴
- 계약은 `docs/design/v0.2.md`의 #12 절

cron 예. `collect`(매시 6분) 뒤에 실행. 규칙 파일은 저장소 루트에서 먼저 설치함.

```sh
sudo install -D -m 0644 rules/collect.yaml /etc/ops-board/collect.yaml
```

```cron
16 * * * * /usr/local/bin/opsboard collect-check --db /var/lib/ops-board/sketch.db --rules /etc/ops-board/collect.yaml --alerts-db /var/lib/ops-board/alerts.db --spans-out /var/lib/ops-board/spans.jsonl --bot-version 0.1.0 --trigger schedule --data-scope internal
```

## SLO 번레이트 알림

```sh
go run ./cmd/opsboard burn --prometheus http://127.0.0.1:20090 --rules rules/burn.yaml --alerts-db out/alerts.db \
  --bot-version 0.1.0 --trigger human --data-scope internal [--alertmanager http://127.0.0.1:9093] [--out out/burn.json]
```

| 판정 | 조건 | 알림 |
|---|---|---|
| `page` | page 창 쌍(1h/5m 14.4배, 6h/30m 6배) 가운데 하나에서 두 창이 모두 배수를 넘음 | page |
| `stopped` | 최근 1시간의 요청이 0이거나 시계열이 없고, 7일 전 같은 창에 `min_requests` 이상 | page |
| `ticket` | ticket 창 쌍(72h/6h 1배)에서 두 창이 모두 배수를 넘음 | ticket |
| `low_traffic` | 걸린 쌍이 없고, 긴 창의 요청이 `min_requests`보다 적어 건너뛴 쌍이 있음 | 앞 상태 유지 |
| `no_data` | 전체 요청의 시계열이 어디에도 없거나, 요청이 있는 창에 `good`의 시계열이 없음 | 앞 상태 유지 |
| `ok` | 나머지 | 해소 |

- 위에서부터 먼저 맞는 것 하나. SLO, 창 쌍, 배수, 요청 하한은 `rules/burn.yaml`. 사람이 PR로 바꿈
- 조회는 코드가 만든 `sum(increase(...))`만 `GET /api/v1/query`로 보냄. 규칙 파일에 PromQL을 적지 않음
- 히스토그램의 `le`는 지표에 있는 문자열 그대로 적음. 로컬 스택은 `1000.0`이고 `1000`은 빈 결과
- 창의 `state`는 `exceeded`, `within`, `low_traffic`, `no_data`. 나쁜 요청 수를 모르는 창의 `long_bad`, `long_burn`, `short_burn`은 `null`
- 조회가 하나라도 실패하면 결과를 내지 않고 알림 상태도 바꾸지 않음
- 종료 코드: 0 판정 완료(알림이 있어도 0), 1 조회나 저장소 실패, 2 인자·규칙 파일 오류, 3 `no_data`가 하나라도 있음(결과와 다른 SLO의 알림은 냄), 4 실행 기록·결과·알림 표시 저장 실패
- 환경 변수 `OPSBOARD_PROMETHEUS_TOKEN`: 있으면 `Authorization: Bearer`로 보냄. 이때 주소는 `https`나 `127.0.0.1`만 받음
- Prometheus의 자료가 72시간보다 짧으면 있는 만큼으로 계산함. 새로 켠 Prometheus의 ticket 쌍은 짧은 기간의 값
- 예약 실행은 봇 정의의 `schedule` 트리거(bot-loop/bot-runtime#31)가 맡음. 그전에 손으로 걸 때의 cron 예(매분). 규칙 파일은 저장소 루트에서 먼저 설치함

```sh
sudo install -D -m 0644 rules/burn.yaml /etc/ops-board/burn.yaml
```

```cron
* * * * * /usr/local/bin/opsboard burn --prometheus http://127.0.0.1:20090 --rules /etc/ops-board/burn.yaml --alerts-db /var/lib/ops-board/alerts.db --spans-out /var/lib/ops-board/spans.jsonl --bot-version 0.1.0 --trigger schedule --data-scope internal >/dev/null
```

### 음소거 확인

- `--alertmanager`를 주면 `GET /api/v2/silences`를 읽음. 음소거를 만들거나 지우지 않음. 토큰 환경 변수는 `OPSBOARD_ALERTMANAGER_TOKEN`
- 음소거한 알림은 `notices`에서 빠지고 `muted`에 `notice`, `silence_id`, `until`로 남음. 음소거가 유효한 동안 `muted`의 `notice.kind`는 `muted`. 만료 뒤에도 열려 있으면 `kind`가 `mute_expired`인 알림으로 다시 냄
- 지금 심각도를 넣은 라벨에 모든 매처가 맞아야 함. ticket에서 page로 오른 발생은 오른 뒤에 시작한 음소거만 적용
- `mute_checked`가 false면 음소거를 확인하지 않은 결과. 조회에 실패하면 알림을 모두 내고 stderr에 경고

## 반응 투표와 음소거 제안

```sh
go run ./cmd/opsboard vote --alerts-db out/alerts.db --fingerprint <지문> --occurrence <번호> \
  --by person:<id> --value <needed|not_needed> [--scores-out out/scores.jsonl]
go run ./cmd/opsboard propose mute --alerts-db out/alerts.db --rules rules/mute.yaml --out-dir out/proposals \
  --bot-version 0.1.0 --trigger human --data-scope internal
```

- `needed`는 「봐야 했음」, `not_needed`는 「안 봐도 됐음」. 한 사람이 한 발생에 한 표이고 다시 내면 마지막 값
- `--by`는 `person:` 뒤에 소문자, 숫자, `_`, `-`. 이메일과 표시 이름은 받지 않음. 본인 확인은 하지 않음
- 표는 `helpful_reaction` Score로도 남음. 새로 만드는 Score 파일은 0600
- 제안 조건은 `rules/mute.yaml`. 14일 안에 4번 이상 발생, 지금 ticket, 「봐야 했음」 0명, 「안 봐도 됐음」 서로 다른 2명 이상. 기간 72h, 같은 알림은 168h 안에 다시 제안하지 않음
- page 알림은 제안하지 않고, 매처에는 `severity="ticket"`을 넣음
- 한 번 실행에 제안 하나. `<out-dir>/<ID>.json`으로 냄. 승인 전까지 알림은 계속 나감. 제출(bot-loop/bot-runtime#29)과 실행(bot-loop/bot-guard#26)은 아직 없음
- 종료 코드: 0 실행 완료(제안이 없어도 0), 1 저장소 실패나 거부한 파라미터(`rejected`), 2 인자·규칙 파일 오류, `--data-scope customer`, 없는 지문이나 발생(`vote`), 4 실행 기록·결과·Score·제안 저장 실패
- 계약은 `docs/design/v0.2.md`의 #9 절

## 이슈 제안

```sh
go run ./cmd/opsboard propose issue --state-db out/candidates.db --targets rules/issue-targets.yaml \
  --fingerprint <지문> --by person:<id> --out-dir out/proposals [--candidates out/candidates.json] \
  --bot-version 0.1.0 --trigger human --data-scope internal
```

- 사람이 후보 하나를 골랐을 때만 부름. `--by`가 `on_behalf_of`가 되고 본인 확인은 하지 않음
- 이슈를 만들 곳은 `rules/issue-targets.yaml`의 서비스 줄. 없는 서비스는 제안할 수 없음
- `open` 후보만 받음. 제안해도 후보 상태는 그대로. 이슈나 대기 제안이 `known` 파일에 나타나면 `candidates`가 `issued`로 옮김
- 로그 후보는 메서드와 라우트가 있을 때만 제안함. 나머지는 사람이 이슈를 만들고 `state issued`로 남김
- `--candidates`는 `candidates` 결과 파일. 지문이 같은 후보의 표본 trace를 본문에 넣음
- `<out-dir>/<ID>.json`과 본문 `<ID>.body.md`를 냄. 같은 후보를 같은 날(UTC) 다시 제안하면 ID가 같고 먼저 낸 파일을 덮지 않음. 두 번째 실행의 `--by`와 본문은 파일에 반영되지 않음
- 본문에서 밖에서 온 값은 CommonMark 코드 스팬으로 감쌈. Jira 마크업에서의 표시는 확인하지 않음
- 제출(bot-loop/bot-runtime#29)과 이슈 생성(bot-loop/bot-guard#7)은 아직 없음
- 종료 코드: 0 제안을 냄, 1 저장소·`candidates` 파일 실패나 상한을 넘은 본문, 2 인자·규칙 파일 오류, `--data-scope customer`, 없는 지문, `open`이 아닌 후보, 근거 없는 후보, 대상이 없는 서비스, 4 실행 기록·결과·제안 저장 실패
- 계약은 `docs/design/v0.2.md`의 #10 절

## 주간 보고

닫힌 ISO 주의 후보 수, 이슈 전환율, 닫힌 이슈의 p50 개선량, 알림 수를 냄. 계약은 `docs/design/v0.2.md`의 #13 절.

```sh
go run ./cmd/opsboard report --week 2026-W51 --db out/sketch.db --state-db out/candidates.db --alerts-db out/alerts.db \
  --issues issues.json --rules rules/report.yaml --slow-rules rules/slow.yaml [--scores-out out/scores.jsonl] [--out out/report.json] \
  --bot-version 0.1.0 --trigger human --data-scope internal
```

- `--issues`는 `ops-board.issues.v1` 파일. 이 저장소는 이슈 추적기를 읽지 않음. `as_of`가 보고 주의 끝보다 이르면 종료 코드 1

```json
{"schema":"ops-board.issues.v1","as_of":"2026-12-28T00:00:00Z",
 "issues":[{"ref":"bot-loop/ops-board#101","dedupe_key":"<후보 지문>","created_at":"2026-12-02T01:00:00Z","closed_at":"2026-12-10T01:00:00Z"}]}
```

- `delta_ms`(Score `p50_delta_ms`)는 「닫힌 뒤 14일의 업무 시간대 p50 - 이슈가 생기기 전 14일의 업무 시간대 p50」. 음수가 개선
- p50은 두 구간의 시간대별 스케치를 각각 병합한 값. 앞뒤 비교라 트래픽 변화와 다른 배포의 영향은 가르지 못함
- 앞 구간 값은 이슈를 처음 본 보고에서 `--state-db`에 저장함. 보관 기간이 35일이라 이슈가 생긴 뒤 3주 안에 보고를 한 번 돌려야 함
- 요청이 0건인 앞 구간 값은 저장하지 않고 다음 실행에서 다시 계산함. 1건 이상이면 처음 값이 남으므로 다른 sketch 저장소를 주지 않게 확인함
- `rules/report.yaml`과 `rules/slow.yaml`의 `timezone`은 UTC와의 차이가 정시 단위여야 함. `Asia/Kolkata` 같은 곳은 종료 코드 2
- 값을 내지 않는 이슈는 `pending`에 이유와 함께 나옴: `too_early`, `few_requests`, `no_baseline`, `after_expired`, `not_applicable`
- 분모가 0인 비율은 `null`
- 전환율을 기다리는 주 수, 구간 일수, 요청 하한은 `rules/report.yaml`. 사람이 PR로 바꿈
- 출력과 Score에 사람 id를 넣지 않음
- 종료 코드: 0 완료, 1 저장소나 이슈 목록의 실패, 2 인자·규칙 파일 오류와 닫히지 않은 주, 4 실행 기록·결과·Score 저장 실패
- `--state-db`는 처음 쓰는 명령이 v3로 올림. `serve`는 올리지 않으므로 옛 파일이면 쓰는 명령을 먼저 한 번 돌림

## 읽기 전용 화면

후보와 근거를 브라우저에서 보고 사람이 고름. 계약은 `docs/design/v0.2.md`의 #11 절.

```sh
go run ./cmd/opsboard serve --addr 127.0.0.1:20081 --db out/sketch.db --state-db out/candidates.db --collect-rules rules/collect.yaml \
  [--alerts-db out/alerts.db] [--candidates out/candidates.json] [--proposal-base <URL>]
```

- `/`는 수집 상태, 열린 알림, 상태별 후보 목록. `/candidate/<지문>`은 근거와 상태 이력
- `--addr`의 호스트는 `127.0.0.1`만 받음. `localhost`, `[::1]`, `0.0.0.0`은 종료 코드 2
- 인증이 없어 같은 기기의 다른 계정도 열 수 있음. 여러 사람이 쓰는 기기에서는 켜지 않음
- `GET`, `HEAD`만 받고, `Host`가 `--addr`과 다르면 403. 스크립트, 외부 글꼴, 외부 이미지가 없음
- 저장소는 요청마다 읽기 전용으로 열고 닫음. 파일을 만들거나 스키마를 올리지 않음. 옛 스키마의 파일은 쓰는 명령을 한 번 돌려야 읽힘
- WAL 파일이라 읽을 때 DB 옆에 `-shm`, `-wal`이 생길 수 있고, 없으면 디렉터리에 쓸 수 있어야 함
- 근거는 `--candidates` 파일에서 지문이 같은 후보의 것. 파일이나 지문이 없으면 「근거 없음」
- 제안 링크는 `<--proposal-base>?candidate=<지문>`. `https` 주소나 `http://127.0.0.1`만 받음. 주지 않으면 `propose issue` 명령을 글로 보임. 링크를 받는 쪽은 아직 없음
- 화면은 제안을 만들지 않고 `open` 후보에만 제안 안내를 보임
- 오류 화면에는 경로와 원인이 없음. 원인은 stderr
- 종료 코드: 0 SIGINT·SIGTERM으로 닫음, 1 포트를 열지 못함, 2 인자·규칙 파일 오류
- 판정과 쓰기가 없어 실행 기록을 남기지 않음

## 알림 초동 카드

알림 하나의 시계열, 대표 trace, 지난주 비교, 최근 배포, 파드 상태를 모아 JSON 하나로 냄. 모델 호출은 없고 원인 문장과 추천 문장을 만들지 않음.

```sh
go run ./cmd/opsboard card --alerts-db out/alerts.db --fingerprint <지문> --rules rules/card.yaml --burn-rules rules/burn.yaml \
  --prometheus http://127.0.0.1:20090 [--tempo http://127.0.0.1:20320] [--out out/card.json] \
  --bot-version 0.1.0 --trigger human --data-scope internal
```

- 지문은 `burn` 결과의 `notices[].fingerprint`. 열린 발생이 없으면 마지막 발생을 씀
- 조회 범위와 SLO별 trace 조건, 배포 위치는 `rules/card.yaml`. 사람이 PR로 바꿈

| 항목 | 내용 |
|---|---|
| `series` | 알림 시각 `range` 앞부터 지금까지 `step`마다 요청 수와 나쁜 요청 비율 |
| `traces` | 같은 기간에서 조건에 맞는 서버 span을 검색해 긴 순으로 `sample_traces`개. 검색된 것 중의 순서라 가장 느린 요청이라는 보장이 없음(`note: among_searched`) |
| `compare` | 알림 시각에 끝나는 1시간과 `compare_offset` 전 같은 창. 자료가 없는 쪽은 빠지고 `empty` |
| `deploys` | 알림 시각 `deploy_lookback` 앞부터 생긴 배포의 ReplicaSet, 최근순 5개. 롤백은 보이지 않음(`note: rollback_not_shown`) |
| `pods` | 배포에 속한 파드의 준비 수와 전체 수, `range` 동안의 재시작 수, 대기 이유별 컨테이너 수 |

- 항목의 `status`: `ok`, `empty`(조회는 됐고 결과가 없음), `failed`(`reason`에 조회 실패 코드), `not_configured`. 다섯 항목은 언제나 있음
- `bad_ratio`는 요청이 없거나 `good`의 시계열이 없으면 `null`
- `deploys`, `pods`는 kube-state-metrics의 `kube_replicaset_created`, `kube_replicaset_owner`, `kube_pod_owner`, `kube_pod_status_ready`, `kube_pod_container_status_restarts_total`, `kube_pod_container_status_waiting_reason`을 읽음
- `burn`의 SLO가 아닌 알림(예: `collect-freshness`)은 다섯 항목 모두 `not_configured`
- 종료 코드: 0 카드를 냄(항목이 실패해도 0, 경고는 stderr), 1 알림 저장소 실패, 2 인자·규칙 파일 오류나 없는 지문, 4 실행 기록이나 결과 저장 실패
- 토큰 환경 변수는 `OPSBOARD_PROMETHEUS_TOKEN`, `OPSBOARD_TEMPO_TOKEN`
- 문자열에는 라벨 값 같은 외부 입력이 섞이므로 그리는 쪽이 이스케이프해야 함
- 메신저 게시는 bot-loop/work-bot의 몫이고 아직 없음
- 계약은 `docs/design/v0.2.md`의 #21 절

### 첫 정보 시간과 멈출 조건

- 도입 전 기준선: 알림이 온 시각부터 사람이 첫 근거(그래프나 trace 링크)를 대화에 올린 시각까지. 20건 이상(가정값)을 사람이 재고 중앙값을 이 절에 적음. 아직 재지 않음
- 도입 뒤: `built_at - fired_at`에 게시 시간을 더한 값
- 게시 시작 한 달 뒤 중앙값이 기준선보다 줄지 않으면 `card`와 게시를 뺌

## 늘 느린 엔드포인트 후보

```sh
go run ./cmd/opsboard candidates --db out/sketch.db --rules rules/slow.yaml --date latest --state-db out/candidates.db \
  --bot-version 0.1.0 --trigger human --data-scope internal [--known known.json] [--tempo http://127.0.0.1:20320] [--out out/candidates.json]
```

- 문턱값은 `rules/slow.yaml`. 사람이 PR로 바꿈
- `--db`는 `sketch`로 만든 파일. 없는 경로는 만들지 않고 종료 코드 1
- `--state-db`는 후보 상태 파일. 없으면 만듦. `--db`와 다른 파일이어야 함
- `candidates`에는 규칙을 만족한 `open` 후보만 남음. `fingerprint`, `state`, `new`, `returned`, `return_count`가 붙음
- `--known`은 이미 이슈가 있는 엔드포인트 목록(`ops-board.known_issues.v1`). 걸린 후보는 `issued`가 됨
- `issued`, `suppressed` 후보는 `excluded`에 `reason`과 함께 남음. 사람이 닫은 후보를 같은 판정 날짜로 다시 실행하면 `reason`이 `resolved`
- 종료 코드: 0 실행 완료, 1 저장소·입력 파일 실패, 2 인자·규칙 파일 오류나 마지막 판정보다 이른 날짜, 3 수집 자료가 없어 판정 불가(결과 JSON은 냄), 4 실행 기록이나 결과를 저장하지 못함. `go run`은 0 아닌 코드를 1로 바꾸므로 구분하려면 빌드한 파일로 실행
- 판정 규칙과 출력 형식은 `docs/design/v0.1.md`의 #3 절

### trace 근거

- `--tempo`를 주면 후보마다 표본 trace를 읽어 `evidence`에 임계 경로 상위 span(`top_spans`)과 순차 호출(`sequential`)을 붙임. 상한은 `rules/slow.yaml`의 `evidence`
- 표본: 가장 최근 느린 날의 업무 시간대에서 `levels_ms[0]` 이상인 요청을 찾아 그날 p50에 가까운 순으로 고름. 없으면 앞선 느린 날(최대 3일)
- `status`: `ok`, `no_sample`, `unavailable`(`reason` 있음), `skipped`(`max_candidates` 밖), `not_requested`
- 조회에 실패해도 후보는 내고 종료 코드는 그대로 0. 경고는 stderr
- 후보 3개에서 연달아 실패하면 남은 후보는 조회하지 않고 `reason`을 `aborted`로 냄
- 상태를 저장한 뒤 근거를 읽다가 `--timeout`에 닿으면 남은 후보의 `reason`을 `timeout`으로 두고 결과를 냄. 종료 코드 0, 실행 기록은 `timeout`
- 순차 호출은 같은 대상의 다른 호출과 겹치지 않은 호출만 셈
- 환경 변수 `OPSBOARD_TEMPO_TOKEN`: 있으면 `Authorization: Bearer`로 보냄. 이때 주소는 `https`나 `127.0.0.1`만 받음
- 계약은 `docs/design/v0.1.md`의 #5 절

## 캐시 미스 비용

```sh
go run ./cmd/opsboard cache-cost --db out/sketch.db --rules rules/slow.yaml --owners rules/cache-owners.yaml \
  --from 2026-12-21T00:00:00Z --to 2026-12-22T00:00:00Z \
  --bot-version 0.1.0 --trigger human --data-scope internal [--top 10] [--tempo http://127.0.0.1:20320] [--out out/cache-cost.json]
```

계측 규칙. OTel 의미 규약에 없는 속성이라 이 저장소가 정함.

| 속성 | 타입 | 뜻 |
|---|---|---|
| `opsboard.cache.key_prefix` | 문자열 | 키의 고정된 앞부분. 예 `item:`. 키 전체를 넣지 않음 |
| `opsboard.cache.hit` | 참거짓 | 적중이면 true |

- 캐시 span은 SERVER가 아닌 span이고, 조회부터 미스 때 원본을 읽어 채우는 일까지 감쌈. 조회만 감싸면 비용이 0에 가깝게 나옴
- 접두사는 `^[A-Za-z][A-Za-z0-9_.:/-]{0,63}$`. ID 모양(숫자 4자리 이상 연속, UUID, 긴 16진수 등)이 들어 있으면 버리고 `rejected.bad_prefix`로 셈
- 길이가 1시간을 넘는 캐시 span은 버림. 접두사는 시간 창마다 500개, 서비스마다 50개까지
- 시간 창의 비용(ms)은 미스 시간 합 - 미스 수 × 적중 평균. 음수는 캐시가 원본보다 느리다는 뜻이라 그대로 냄
- `hit_baseline`: `hour`(그 창의 적중 평균), `range`(그 창에 적중이 없어 범위 평균), `none`(범위에도 없어 0). 여러 창이면 가장 약한 것
- `--to`는 닫힌 시간 창의 끝(지금보다 5분 이상 지난 정시)까지
- `--tempo`를 주면 비용 상위 `--top`개의 표본 미스(`evidence.sample_traces`개)가 요청의 임계 경로에 있는지 `critical_path`에 셈
- 조회에 실패한 접두사는 `critical_path.status`가 `unavailable`이고 종료 코드는 그대로 0. 접두사 3개에서 연달아 실패하면 남은 상위 접두사는 조회하지 않고 `reason`을 `aborted`로 냄. 성공한 조회(`ok`, `no_sample`)가 끼면 처음부터 셈
- 임계 경로를 확인하다가 `--timeout`에 닿으면 순위와 그때까지 확인한 결과를 냄. 남은 상위 접두사는 `unavailable`, `reason`은 `timeout`. 종료 코드 0, 실행 기록은 `timeout`. 순위를 계산하기 전에 닿으면 결과 없이 종료 코드 1
- 저장소와 경로는 `rules/cache-owners.yaml`에서 `(service, key_prefix)`가 같은 줄을 씀. 없으면 `null`. 사람이 PR로 고침
- 계약은 `docs/design/v0.1.md`의 #6 절

## 운영 로그의 조용한 오류

알림이 울리지 않은 오류를 닫힌 ISO 주(규칙 시간대) 단위로 후보로 만듦. 계약은 `docs/design/v0.2.md`의 #22 절.

```sh
go run ./cmd/opsboard log-errors --week 2026-W51 --logs out/logs --rules rules/logs.yaml \
  --state-db out/candidates.db --alerts-db out/alerts.db --checkout demo-shop=<소스 사본> \
  --bot-version dev --trigger human --data-scope internal
```

- 입력: `--logs` 디렉터리의 `*.jsonl`. 한 줄이 `ExportLogsServiceRequest` JSON 하나
- 오류: `severityNumber` 17 이상. 번호가 없으면 `severityText`가 `ERROR`, `FATAL`
- 고르기: `min_count`, `min_days`를 채우고, 오류가 난 시간 가운데 같은 서비스의 알림이 없던 시간이 있는 것. 수가 많은 순
- 상한: 새로 만들거나 되돌아오는 로그 후보는 주에 `max_new_per_week`(최대 5)개. 다시 실행해도 늘지 않음
- `candidates`에는 이번 실행에서 새로 만들었거나 되돌아온 것만 있음. 다시 실행하면 `known`으로 셈. 저장된 후보는 `state list`로 봄
- `open`, `issued`, `suppressed` 후보는 다시 만들지 않음. 거절 기한이 지났거나, 닫은 뒤 다음 주에 다시 보이면 되돌아온 후보
- 티켓은 만들지 않음. 후보를 사람이 고름
- 종료 코드: 그 주의 로그 줄이 0이면 3(상태를 바꾸지 않음), 깨진 줄이나 `resourceSpans` 줄이 있으면 1, 마지막으로 판정한 주보다 이른 주와 `--data-scope customer`는 2
- 템플릿은 첫 줄에서 따옴표 안, `@` 토막, UUID, 긴 16진수, 숫자를 `*`로 바꾼 것. 자유 문장의 이름이나 주소는 남을 수 있음
- `is'값'`처럼 단어에 붙은 작은따옴표는 그 뒤를 모두 `*`로 바꿈. `ma'am`, `rock'n'roll`처럼 축약형이 아닌 단어도 뒤가 지워짐
- `is' 값'`, `q'값'`, `is't 값'`처럼 복수 소유격, 이름, 축약형과 앞모양이 같은 작은따옴표는 뒤에 짝이 될 작은따옴표가 있으면 그 뒤를 모두 `*`로 바꿈. `can't load users' table`과 닫히지 않은 `can't open 'kim`도 `can'*`가 됨. 뒤의 따옴표가 저희끼리 짝이 맞으면(`users' token 'x'`) 아포스트로피로 봄
- 값이 남는 경우: 앞 4 KiB의 첫 줄 안에서 닫히지 않은 것(`q'값`), 값 안의 따옴표가 저희끼리 짝이 맞고 닫는 따옴표가 없는 것(`is' 값 'x'`), 값을 닫는 따옴표가 뒤의 따옴표와 짝이 맞는 것(`is' 값:'을 'x`), 숫자 뒤의 작은따옴표에 이어 나온 것(`table2' name '값'`). 앞의 셋은 아포스트로피가 든 보통 문장과 모양이 같아 가르지 못함
- 가리는 규칙이 바뀌면 해당 문장의 템플릿과 지문도 바뀜. 새 후보로 잡히고 앞 후보의 거절, 이슈 연결은 이어지지 않음. 이미 저장한 템플릿은 다시 가리지 않음
- 코드 대조: 템플릿의 가장 긴 조각(12바이트 이상)을 `--checkout`에서 찾음. 결과에는 저장소 이름, 상대 경로, 줄 번호만 넣음

Collector의 로그 파일 설정 예. `opsboard`는 이 파일이 있는 디렉터리를 `--logs`로 읽음.

```yaml
exporters:
  file/logs:
    path: /data/logs/logs.jsonl
    rotation:
      max_megabytes: 50
      max_backups: 20
service:
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [file/logs]
```

- 회전으로 지워지기 전에 한 주 분량이 남도록 `max_megabytes`, `max_backups`를 정해야 함

## 게이트웨이 접근 로그

`block` 패키지가 읽는 형식과 클라이언트 IP 규칙. 상한, 버리는 이유, 경로 정리는 `docs/design/v0.3.md`의 #14 절. `propose block`이 이 패키지로 읽음.

- 한 줄에 JSON 객체 하나. 키는 `time`(RFC 3339), `peer`, `xff`, `path`, `status`. 모르는 키는 무시
- 클라이언트 IP는 신뢰할 프록시 홉 수로만 정함. 0이면 `peer`, N이면 게이트웨이가 덧붙인 `peer`를 뗀 XFF의 오른쪽에서 N번째
- 홉 수가 1 이상이면 `peer`와 그 사이의 항목이 `trusted_proxies` 안이어야 함. XFF가 모자라면 `peer`로 물러나지 않고 버림

Envoy 1.40.2의 설정 예.

```yaml
log_format:
  json_format:
    time: "%START_TIME%"
    peer: "%DOWNSTREAM_DIRECT_REMOTE_ADDRESS_WITHOUT_PORT%"
    xff: "%REQ(X-FORWARDED-FOR)%"
    path: "%PATH(NQ:PATH)%"
    status: "%RESPONSE_CODE%"
```

- `path`에 `X-ENVOY-ORIGINAL-PATH`나 `ORIG_OR_PATH`를 쓰지 않음. `use_remote_address: false`인 Envoy는 클라이언트가 보낸 값을 그대로 기록함
- `peer`에 `%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%`를 쓰지 않음. XFF의 주소가 모자라면 자기 로드밸런서가 클라이언트로 보임
- 경로를 고쳐 쓰는 라우트가 있으면 규칙의 경로는 고친 뒤의 경로
- `use_remote_address: true`면 로그의 `xff` 끝에 `peer`가 붙음(`peer_in_xff: true`)
- 게이트웨이의 요청 헤더 상한(Envoy 기본 60KiB)을 85KiB보다 올리면 헤더를 부풀려 로그 줄이 `too_long`으로 버려지게 할 수 있음

합성 로그. `--end`가 없으면 지금 시각의 분에서 끝나는 5분 창.

```sh
go run ./local/accessgen --out out/access/access.jsonl --seed 1 --hops 1 --forged-xff 192.0.2.1
```

## 차단 제안

5분 창의 IP·경로별 요청 수와 4xx 비율을 `rules/block.yaml`로 판정하고, 만료(`ttl`)가 있는 `block_ip` 제안을 파일로 냄. 차단은 하지 않음. 계약은 `docs/design/v0.3.md`의 #15 절.

```sh
go run ./cmd/opsboard propose block --logs out/access --rules rules/block.yaml --alerts-db out/alerts.db \
  --out-dir out/proposals --bot-version dev --trigger human --data-scope internal
```

- 입력: `--logs` 디렉터리의 `*.jsonl`. 창 시작보다 먼저 마지막으로 고친 파일은 건너뜀. 회전은 이름을 바꾸는 방식이어야 함
- 판정 창: (지금 - `grace`)를 분으로 내린 시각까지의 `window`
- 오류는 4xx만. 5xx는 우리 쪽 장애라 세지 않음
- 제외: 사설·예약·터널 대역(`protected`), `trusted_proxies`(`trusted_proxy`), `never_block`. `rules/block.yaml`의 값은 예시이고 실제 대역은 배포 설정에 둠
- 대상은 `max_targets`개까지 알림으로 열고, 알림이 있는 대상 하나만 제안함. 같은 게이트웨이의 `cooldown` 안 제안과 겹치면 건너뜀. 지난 24시간의 제안이 `max_per_day`에 닿으면 내지 않음
- 로그의 문자열은 결과, 알림, 제안, span, stderr에 넣지 않음
- 종료 코드: 0 판정 완료(제안이 없어도 0), 1 `--logs`나 저장소 실패, 거부한 파라미터, 2 인자·규칙 파일 오류와 `--data-scope customer`, 3 창 안에 쓸 수 있는 줄이 0(알림을 닫지 않음), 4 실행 기록·결과·제안 저장 실패

cron 예(매분). 창보다 긴 간격으로 돌리면 그 사이의 공격을 놓침.

```cron
* * * * * cd /srv/ops-board && ./opsboard propose block --logs /data/access --rules rules/block.yaml --alerts-db out/alerts.db --out-dir out/proposals --out out/block.json --bot-version 0.3.0 --trigger schedule --data-scope internal
```

## 주간 차단 보고

닫힌 ISO 주의 차단 제안 수, 승인까지 걸린 시간, 적용 확인 실패, 오차단, 만료 지난 규칙을 냄. 계약은 `docs/design/v0.3.md`의 #17 절.

```sh
go run ./cmd/opsboard block-report --week 2026-W53 --records block-records.json --alerts-db out/alerts.db \
  --rules rules/block-report.yaml --bot-version 0.1.0 --trigger human --data-scope internal [--out out/block-report.json]
```

- 낸 제안은 `propose block`이 남긴 `--alerts-db`에서 읽음. 읽기 전용으로 열며, 없는 파일, 빈 파일, 스키마 버전이 다른 파일은 실패(종료 코드 1)
- `--records`의 한 객체에 같은 키가 두 번 있으면 실패
- 승인, 실행, 게이트웨이 규칙은 `--records` 파일에서 받음. 이 파일을 만드는 쪽(bot-loop/ops-board#16)은 아직 없음
- 시간대와 만료 뒤 봐주는 시간(`expiry_grace`)은 `rules/block-report.yaml`. 사람이 PR로 바꿈

```json
{"schema":"ops-board.block_records.v1","as_of":"2027-01-04T00:30:00Z",
 "proposals":[{"id":"<제안 문서 ID, 64자리 16진수>","submitted_at":"2026-12-28T01:01:00Z",
   "approved_at":["2026-12-28T01:04:00Z","2026-12-28T01:09:00Z"],
   "execution":{"started_at":"2026-12-28T01:09:05Z","result":"applied","readback_ok":true},
   "wrong_block_at":null}],
 "gateways":[{"name":"local-envoy","observed_at":"2027-01-04T00:20:00Z",
   "rules":[{"cidr":"203.0.113.7/32","expires_at":"2026-12-28T02:09:05Z"}]}]}
```

| 필드 | 규칙 |
|---|---|
| `as_of` | 기록을 만든 시각. 보고 주의 끝 이상, 지금 이하 |
| `approved_at` | 승인 시각 목록. 없으면 `[]`. 승인자는 받지 않음 |
| `execution` | 실행하지 않았으면 `null`. `result`는 `applied`, `failed`. `readback_ok`는 확인하지 않았으면 `null` |
| `wrong_block_at` | 오차단으로 해제 사유가 정해진 시각. 없으면 `null` |
| `gateways` | 게이트웨이마다 한 번. `observed_at`은 보고 주의 끝 이상, `as_of` 이하. 보고 주의 제안이 쓴 게이트웨이는 모두 있어야 함 |
| `rules` | 관리하는 규칙 전부. 사람이 따로 둔 영구 차단은 넣지 않음. 만료가 없으면 `expires_at`이 `null` |

- 모든 필드가 있어야 함. 모르는 필드, 빠진 필드, 16MiB를 넘는 파일은 거부함
- 오차단 수(`wrong_blocks`)는 하한임. 사람이 만료 전에 해제하며 이유를 적은 것만 잡힘. 만료로 끝난 잘못된 차단은 세지 못함
- 승인은 두 번째 승인 시각의 주에 셈. 30분 안에 승인이 둘이 되지 않은 것은 제출한 주의 `unapproved`
- `execution`은 `readback_failed`, `apply_failed`, `readback_unknown`, `applied` 순으로 하나에만 셈. 확인하지 않은 적용은 성공이 아님
- `overdue`는 주와 무관하게 `observed_at`에 남아 있던 규칙
- 알림 저장소의 내용은 고치지 않음. WAL 파일이라 읽은 뒤 DB 옆에 `-shm`, `-wal`이 남고, 두 파일이 없으면 디렉터리에 쓸 수 있어야 함
- 종료 코드: 0 보고를 냄(경고가 있어도 0), 1 기록 파일이나 저장소 실패, 2 인자·규칙 파일 오류와 닫히지 않은 주, 4 실행 기록이나 결과 저장 실패

## 실행 기록

`burn`, `card`, `collect`, `collect-check`, `candidates`, `cache-cost`, `propose mute`, `propose issue`, `propose block`, `log-errors`, `report`, `block-report`는 실행마다 `record.Span`(bot-record v0.1.1) 한 줄을 `--spans-out`(기본 `out/spans.jsonl`)에 붙임.

- 필수 인자: `--bot-version`, `--trigger`(`human`, `schedule`, `interject`, `bot`), `--data-scope`(`internal`, `customer`)
- 순서: 인자·규칙 파일 확인 → 판정과 상태 반영 → span 검증과 `--spans-out` 열기 → 결과 쓰기 → 제안 문서를 `--out-dir`의 임시 파일로 준비(`propose mute`, `propose issue`, `propose block`) → span 저장 → 제안 문서 이름 바꾸기 → 알림을 내보냈거나 제안했다는 표시(`burn`, `collect-check`, `propose mute`, `propose block`)
- span 검증에 걸리거나 파일을 열지 못하면 결과를 내지 않고 종료 코드 4. 결과를 쓴 뒤 span 줄을 붙이지 못하면(디스크 가득 참 등) 결과는 이미 나간 상태이고 종료 코드 4이며 표시와 제출은 하지 않고 준비한 임시 파일은 지움
- 인자·규칙 파일 오류는 실행 전이라 span이 없음. 그 뒤의 실패(주말 날짜, 이른 날짜 포함)는 `failure`나 `timeout`으로 남음
- 결과 쓰기에 실패하면 종료 코드 4이고 span은 `failure`. `bot.output_ref`와 `bot.proposed_action`은 넣지 않고, 수와 지문은 이미 반영한 판정이라 남김. 다만 `propose`가 만든 제안은 나가지 않았으므로 `bot.ops_board.proposed`는 0(`block-report`의 `proposed`는 저장소에서 읽은 수라 그대로). 닫힌 파이프(SIGPIPE)도 같음
- 제안 문서를 준비하지 못하면(`--out-dir` 권한, 디스크 가득 참 등) 종료 코드 4이고 span은 `failure`(시간 상한에 닿았으면 `timeout`). `bot.proposed_action`은 넣지 않고 `bot.ops_board.proposed`는 0. 결과는 이미 나갔으므로 `bot.output_ref`는 남김
- 표시의 실패와 준비를 마친 제안 문서의 이름 바꾸기 실패는 span을 남긴 뒤라 종료 코드 4여도 span은 `success`나 `undecidable`. 이름 바꾸기에 실패한 실행은 문서 없이 `proposed`가 1로 남음
- 런타임 워커의 처리기는 `runrecord.Own`의 전용 속성만 넘기고 필수 속성 여섯 개는 bot-runtime이 채움. `Own`도 `Validate`를 거치고, 실행 상태가 없거나 목록 밖이면 오류. `Latency`를 비우면 `bot.latency_ms`를 넣지 않아 런타임이 잰 시간이 남음
- 런타임은 상태를 받지 못한 성공을 `success`로 적으므로, 판정 불가인 실행은 처리기가 `bot.execution_status`를 `undecidable`로 함께 남겨야 함
- `state` 명령은 span 대신 상태 파일의 `candidate_event`에, `vote`는 알림 저장소의 `vote_event`에 남음
- 서비스 이름, 라우트, span 이름, 오류 문구는 span에 넣지 않음

| 속성 | 값 |
|---|---|
| `bot.id` | `ops-board` |
| `bot.version`, `bot.trigger`, `bot.data_scope` | 인자 값 |
| `bot.task_key` | `slow-candidates:<날짜>`, `cache-cost:<from>/<to>`, `collect:<to>`, `collect-check:<실행 시각의 정시>`, `burn:<실행 시각의 분>`, `card:<알림 지문>`, `propose-mute:<UTC 날짜>`, `propose-issue:<후보 지문>`, `log-errors:<ISO 주>`, `report:<ISO 주>`, `propose-block:<창 끝>`, `block-report:<ISO 주>`. 다시 실행해도 같은 값 |
| `bot.execution_status` | `success`, `undecidable`(종료 코드 3), `timeout`(`--timeout` 초과), `failure`(`collect-check`가 문제를 찾은 종료 코드 5, `propose mute`와 `propose block`이 파라미터를 거부한 종료 코드 1 포함) |
| `bot.rule_id`, `bot.rule_version` | 규칙 파일(`rules/slow.yaml`, `rules/collect.yaml`, `rules/burn.yaml`, `rules/card.yaml`, `rules/mute.yaml`, `rules/logs.yaml`, `rules/issue-targets.yaml`, `rules/report.yaml`, `rules/block.yaml`, `rules/block-report.yaml`)의 `id`와 파일 해시. `collect`는 없음 |
| `bot.output_ref` | 결과 JSON의 SHA-256. 결과를 내지 못하면 없음 |
| `bot.latency_ms` | 실행 시간 |
| `bot.ops_board.command` | `burn`, `card`, `collect`, `collect-check`, `candidates`, `cache-cost`, `propose-mute`, `propose-issue`, `propose-block`, `log-errors`, `report`, `block-report` |
| `bot.proposed_action` | `propose`가 제안을 냈을 때만. 액션, 대상(`mute`는 `alert:<지문>`, `issue`는 저장소나 프로젝트, `block`은 차단 대상 대역), 규칙 id·버전·지문 |
| `bot.on_behalf_of` | `propose issue`의 `--by` |
| `bot.ops_board.<수>` | `candidates`: `candidates`, `new`, `returned`, `suppressed`, `issued`, `resolved`, `undecided`, `stopped`, `evidence_missing`. `cache-cost`: `prefixes`, `unmapped`, `evidence_missing`. `collect`: `files`, `documents`, `duplicate_documents`, `spans`, `accepted`, `rejected`, `export_rows`, `empty_windows`. `collect-check`: `problems`, `runs`, `received`, `notices`. `burn`: `slos`, `page`, `ticket`, `stopped`, `low_traffic`, `no_data`, `notices`, `muted`(`--alertmanager`가 없으면 0). `propose-mute`: `alerts`, `eligible`, `proposed`, `cooling_down`, `over_limit`, `rejected`. `propose-issue`: `proposed`. `propose-block`: `records`, `dropped`, `clients`, `targets`, `excluded`, `over_limit`, `cooling_down`, `waiting`, `proposed`, `rejected`, `notices`. `card`: `items_ok`, `items_empty`, `items_failed`, `items_not_configured`. `log-errors`: `records`, `errors`, `templates`, `alerted`, `known`, `new`, `returned`, `over_limit`, `unparsed`. `report`: `new`, `returned`, `converted`, `deltas`, `pending`, `notices`, `scores`. `block-report`: `proposed`, `missing`, `approved`, `unapproved`, `apply_failed`, `readback_failed`, `readback_unknown`, `wrong_blocks`, `overdue`. `rejected`는 집계에 넣지 못한 서버 span(시각 이상, 서비스·라우트·메서드 거부, 키 상한). 실패하면 없음 |
| `bot.ops_board.fingerprints` | 새로 나왔거나 되돌아온 후보의 지문. 최대 50개, 넘은 수는 `fingerprints_omitted` |

- `evidence_missing`은 근거 `status`가 `ok`가 아닌 후보(접두사) 수. `--tempo`를 주지 않으면 전부

## 후보 상태

- 지문: 느린 엔드포인트는 규칙 id, 서비스, 메서드, 라우트, 로그 오류는 규칙 id, 서비스, scope, 템플릿의 SHA-256. 규칙의 문턱값을 고쳐도 같은 후보
- `state list` 출력은 `ops-board.candidate_list.v2`. `kind`가 `slow_endpoint`면 `endpoint_id`, `level_ms`, `slow_days`, `log_error`면 `service`, `scope`, `template`, `log_count`, `log_days`, `code`

| 상태 | 뜻 | 바꾸는 쪽 |
|---|---|---|
| `open` | 아직 사람이 보지 않았거나 결정하지 않음 | 규칙 판정, `reopen` |
| `suppressed` | 사람이 거절함. 누가, 왜, 언제까지(최대 180일)인지가 필수 | `suppress` |
| `issued` | 이슈나 이슈 제안이 있음 | `issued`, `--known` |
| `resolved` | 규칙을 만족하지 않게 됨 | 규칙 판정, `resolve` |

- `resolved` 후보가 다시 규칙을 만족하면 `open`이 되고 `return_count`가 1 늘어남
- 같은 판정 날짜를 다시 실행해 결과가 뒤집히면 되돌아옴으로 세지 않고 뒤집기 전 상태(`open`, `issued`)로 복구함
- 되돌아온 날짜를 다시 실행해 `not_satisfied`로 닫히면 그 날짜의 되돌아옴은 취소. `return_count`, `returned_on`, 주간 보고의 되돌아온 수가 앞 값으로 돌아감. 다시 `satisfied`가 되면 되살림. 사람이 닫거나 거절한 후보는 판정이 닫지 않으므로 그대로
- 사람이 `resolve`한 후보의 `resolved_on`은 실행 날짜가 아니라 그때까지 마지막으로 판정한 날짜. 그 날짜를 다시 실행해도 `resolved`로 남고, 다음 날짜의 판정부터 되돌아옴
- 자료가 부족해 판정하지 못한 날은 상태를 바꾸지 않음
- 거절 기한이 지나면 다음 판정에서 `open`으로 돌아옴

```sh
go run ./cmd/opsboard state list --state-db out/candidates.db [--state open]
go run ./cmd/opsboard state suppress --state-db out/candidates.db --fingerprint <지문> --by <누구> --reason <이유> --until <2006-01-02>
go run ./cmd/opsboard state issued   --state-db out/candidates.db --fingerprint <지문> --by <누구> --ref <참조>
go run ./cmd/opsboard state resolve  --state-db out/candidates.db --fingerprint <지문> --by <누구> --reason <이유>
go run ./cmd/opsboard state reopen   --state-db out/candidates.db --fingerprint <지문> --by <누구> --reason <이유>
```

- 허용 전이: `suppress`와 `issued`는 `open`에서, `resolve`는 `open`·`issued`에서, `reopen`은 `suppressed`·`resolved`에서
- `--by`는 적은 대로 저장함. 본인 확인은 하지 않고 DB 파일에 쓸 수 있는 사람만 실행할 수 있음
- 상태 파일은 집계 파일과 달리 다시 만들 수 없음. 자동으로 지우지 않음

## 검증

```sh
gofmt -l .
go vet ./...
golangci-lint run ./...
go test -race ./...
```

## 확인한 것과 못 한 것

- `sketch`, `export`: 합성 span으로 `go test -race`를 돌려 분위수 상대 오차, 병합, 키 수 상한, 원시 경로 거부, 골든 내보내기를 확인함
- `local/`: `go test -race`로 compose의 루프백 바인딩과 다이제스트 고정, 시나리오 거부, 데모 span, 부하 실패 집계를 확인함. 테스트에는 Docker가 필요 없음
- 로컬 스택: 위 절차를 VM에서 Docker를 돌리는 arm64 macOS에서 실행함. Linux 호스트의 `LOCAL_UID` 매핑은 확인하지 못함
- CI는 compose 파일의 문법까지만 검사하고 스택을 띄우지 않음
- 스택을 하루 이상 돌린 적 없음
- 위 실행의 `spans.jsonl`을 임시 코드로 `sketch`, `export`에 넣어 서버 span 300개가 창 줄 4개가 되는 것을 확인함. `collect`가 생기기 전의 확인이고, `collect`를 로컬 스택의 출력에 붙여 보지는 않음
- Tempo 조회 응답은 `sketch`에 넣어 보지 못함
- 라우트 괄호 판정과 `null` 입력: 합성 라우트와 문서로 `go test -race`를 돌려 확인함. 웹 프레임워크 전체의 라우트 표기는 확인하지 못함. Flask 변환기 인자 표기는 합성 라우트로만 확인했고 실제 Flask 앱의 span으로는 확인하지 않음. 공백(`any(a, b)`), 따옴표 항목, 위치 인자, 네 자리 이상 숫자 값은 거부함. `{id:98765432?}`, `{id:int=98765432}`, `(/:id/98765432)`처럼 값에 다른 글자가 섞인 경로는 통과함
- 키 수 상한 2,000(창)·300(서비스)은 가정값. 운영 자료로 다시 정해야 함. 운영 부하의 수집 시간과 SQLite 쓰기 지연도 재지 않음
- `rules`, `opsboard candidates`: 합성 span으로 N일 경계, 업무 시간대 밖, 요청 0, 완전 정지, 종료 코드를 `go test -race`로 확인함
- 기준값이 실제 서비스에 맞는지는 확인하지 못함. 운영 자료 2주치로 후보 수를 본 뒤 사람이 고침
- 공휴일은 따로 다루지 않음. 요청이 줄면 모르는 날이 되고 그대로면 업무일로 셈
- ontology 저장된 질의(bot-loop/ontology#28)는 아직 없어 `--known`은 손으로 만든 파일로만 확인함
- `candidate`, `internal/sqlitedb`, `opsboard state`: 합성 판정과 합성 span으로 지문 고정 값, 재등장, 되돌아온 후보, 거절 만료, 롤백, 다른 저장소 파일 거부를 `go test -race`로 확인함
- 상태 저장소의 스키마 올리기는 시험용 두 단계로만 확인함. 여러 프로세스가 동시에 상태를 바꾸는 상황은 시험하지 않음
- 라우트 표기가 바뀐 배포는 새 지문이 됨. 자동으로 잇지 않음
- 거절 상한 180일은 가정값
- `opsboard collect`: 고정 span 파일로 골든 출력과의 일치, 쓰는 중인 줄, 회전, 깨진 입력, 정리 순서, 파일 권한, 실행 기록을 `go test -race`로 확인함
- 읽는 쪽 계정: arm64 Linux 컨테이너에서 디렉터리 `10001:20000` `2750`에 `collect`를 실행해 파일이 `0640`임을 확인함. 그룹의 다른 사용자는 읽기 성공·쓰기 거부, 그룹 밖 사용자는 읽기 거부
- ontology 수집기(bot-loop/ontology#19)와의 실제 연결, 쿠버네티스 `fsGroup`, 하루 수 GB가 넘는 입력의 실행 시간은 확인하지 못함. 매번 전부 다시 읽으므로 Collector의 `max_backups`로 입력 크기를 제한해야 함
- 디렉터리 준비와 규칙 파일 설치 명령: arm64 Linux 컨테이너(Debian, `sudo` 없이 root)에서 실행한 뒤 수집 계정으로 `collect`, `collect-check` cron 명령을 한 번씩 돌림. 읽는 계정은 `export/`를 읽고 그 밖의 계정은 거부됨
- cron 예는 실제 호스트의 cron으로 실행하지 않음. `burn`, `propose block` cron 명령은 돌리지 않음. `opsboard`를 주기 실행하는 구성과 `/usr/local/bin/opsboard` 설치 절차는 저장소에 없음
- 제안 문서와 `--out` 결과의 권한(#43): `go test -race`로 권한 값만 확인함. 다른 사용자 계정으로 읽는 확인은 돌리지 않음
- `runrecord`, 실행 기록: 합성 span으로 `Validate`, 종료 코드, 실패 기록, 저장 실패, 라우트 미포함을 `go test -race`로 확인함
- 봇 정의는 bot-loop/bot-runtime#59로 등록됨(`enabled: false`). bot-runtime 61f8533의 `reconcile-expect -bots bots`가 낸 대사 기대 목록에 `ops-board`가 `min_runs` 0으로 있음
- `runrecord.Own`의 속성을 bot-runtime 61f8533의 `runrecord.Execute`에 넣어 실행 기록 span이 나오는 것을 임시 테스트로 확인함
- 런타임 처리기 `ops-board`(bot-loop/bot-runtime#39)가 없어 운영 실행의 대사는 확인하지 못함
- `evidence`: 합성 trace와 가짜 Tempo 서버로 임계 경로, 순차 호출, ID 형식, 토큰·응답 상한·이름 가리기를 `go test -race`로 확인함
- 로컬 스택의 Tempo 3.1.2에서 데모 `/orders/{id}` trace 하나를 읽어 `GET /stock/{id}` 순차 호출 6회가 임계 경로에 있는 것을 확인함. 만든 과거 자료가 없어 `opsboard candidates --tempo`를 실제 Tempo에 붙여 보지는 못함
- 표본 수 등 `evidence`의 값은 가정값. 잘린 trace(`PARTIAL`) 응답, 여러 서비스에 걸친 trace의 시계 차이, 대용량 Tempo의 검색 시간은 확인하지 못함
- Tempo 무응답 때의 중단과 `--timeout` 처리는 가짜 Tempo로 확인함. 요청 제한 시간은 테스트에서 100ms로 줄였고, 실제 30초로 세 후보를 기다리는 실행은 하지 않음
- `cache-cost`의 연속 실패 중단은 100ms로 줄인 요청 제한 시간의 가짜 Tempo로 확인함. 중단 전까지는 접두사마다 30초를 기다림
- 응답은 하지만 느린 Tempo는 중단하지 않음. `--timeout`까지 읽고 `candidates`는 남은 후보를, `cache-cost`는 남은 상위 접두사를 `timeout`으로 냄
- `cache-cost`: 합성 span으로 순위, 시간대별 합, 적중 없는 창, 음수, 접두사 거부와 상한, v1 파일 올리기를 `go test -race`로 확인함
- 로컬 스택에서 데모 부하 30초를 `spans.jsonl`로 받아 임시 코드로 `sketch`에 넣고 `cache-cost --tempo`를 실행함. `item:` 적중 28, 미스 9, 표본 3건 모두 임계 경로 위. 닫힌 창을 기다리지 않으려고 사본에서 시계를 2시간 앞으로 둠
- 실제 서비스에는 `opsboard.cache.*` 속성을 내는 계측이 없음. 붙이기 전까지 데모와 합성 span으로만 확인
- v1 파일일 때 이미 넣은 문서의 캐시 span은 다시 넣어도 세지 않음
- 접두사 수 상한 500·50은 가정값
- `collect-check`, `alert`: 합성 span과 고정 시각으로 멈춤과 정상 0건 구분, 시간대 경계, 알림 1회·심각도 상향, 결과 쓰기 실패 뒤 재발송을 `go test -race`로 확인함
- `rules/collect.yaml`의 값은 가정값. 실제 `collect` 주기 실행에 붙여 보지 않았고, cron 예도 실행하지 않음
- `burn`, `metrics`, `internal/backend`: 가짜 Prometheus로 창 하나만·둘 다 넘는 경우, 경계, 완전 정지, 조회 실패와 `no_data`에서 알림 유지, 토큰·리다이렉트·응답 상한을 `go test -race`로 확인함
- 로컬 스택의 Prometheus 3.17.0에 데모 부하 180초(5rps)를 주고 `burn`을 실행해 `demo-shop-latency`가 `page`(번레이트 25), 다시 실행하면 알림 0건임을 확인함. 부하를 멈춘 뒤 `stopped`의 창을 1분, 비교 시점을 3분 앞으로 줄인 사본 규칙에서 `stopped`를 확인함
- 7일 전 자료가 있는 상태의 `stopped`, 오류가 있는 SLO, 데모 밖 서비스의 지표 이름과 목표값은 확인하지 못함. `objective`, `min_requests`, 데모 SLO 두 개는 가정값
- 0부터 시작하지 않는 오류 시계열은 `increase`가 첫 표본 앞의 증가를 세지 못함
- `burn`은 SLO마다 조회 11번을 차례로 보냄. 부하가 큰 개발 기기의 로컬 스택에서 SLO 2개 실행이 18~28초였고 한 번은 조회 시간 상한(30초)에 걸려 종료 코드 1. 운영 Prometheus의 조회 시간은 재지 않음. 매분 실행 전에 확인 필요
- `card`: 가짜 Prometheus와 Tempo로 다섯 항목, 항목별 조회 실패, 빈 결과, 대표 trace 순서, 다른 배포의 ReplicaSet·파드 제외, 설정한 두 곳 밖의 호출 0회를 `go test -race`로 확인함
- 로컬 스택에서 데모 부하 180초 뒤 `burn`의 지문으로 `card`를 실행해 `series`, `traces`는 `ok`, `compare`, `deploys`, `pods`는 `empty`임을 확인함. Tempo를 멈추고 다시 실행하면 `traces`만 `failed`(`connect`)
- `card`의 `deploys`, `pods`는 kube-state-metrics가 붙은 환경에서 확인하지 못함. 이름과 라벨은 v2.21.0 문서 기준이고 `rules/card.yaml`의 값과 데모 대상은 가정값
- 첫 정보 시간의 기준선과 한 달 뒤 비교, 메신저 게시는 하지 않음
- `vote`, `propose mute`, 음소거 확인: 합성 신호와 가짜 Alertmanager로 조건 만족·미달, 넓은 매처 거부, 심각도 상향, 만료, 조회 실패, 재제안 간격을 `go test -race`로 확인함
- 실제 Alertmanager에 붙여 `burn --alertmanager`를 실행해 보지는 않음. 응답 형식은 v0.35.1 openapi 기준
- `rules/mute.yaml`의 `duration`, `cooldown`은 가정값. 실제 투표와 운영 알림으로는 확인하지 않음
- 제안의 제출, 승인, 실행과 Score 전송은 확인하지 못함
- `propose issue`: 합성 후보로 파라미터와 본문 골든, 상태별 거부, 본문 주입, 길이 상한, 같은 날 재실행을 `go test -race`로 확인함. bot-approval 승인에서 bot-guard 이슈 생성까지의 연결, GitHub에서의 본문 표시는 확인하지 못함
- `log-errors`: 고정 로그와 합성 알림으로 심은 오류, 두 번 실행, 6번째 후보, 거절·되돌아옴, v1 후보 파일 올리기를 `go test -race`로 확인함
- Collector 0.167.0의 file exporter에 OTLP 로그 5건을 보내 만든 파일에 `log-errors`를 두 번 실행해 후보 1건 뒤 0건을 확인함. 실제 운영 로그의 후보 품질은 확인하지 못함
- 같은 로그 줄이 두 파일에 있으면 두 번 셈. 로그 `trace_id`로 근거를 붙이지 않음. 문장을 실행 중에 만드는 코드는 `not_found`
- `rules/logs.yaml`의 `max_new_per_week` 밖의 값은 가정값
- `serve`, `screen`, 읽기 전용 열기: `httptest`와 합성 저장소로 렌더링, 이스케이프, `Host`·메서드 거부, 응답 헤더, 쓰기 거부를 `go test -race`로 확인함. arm64 macOS에서 `127.0.0.1:20081`에 띄워 `curl`로 200·403·405와 후보 상세를 확인함. 브라우저에서 CSP와 스타일 적용은 확인하지 못함
- 위 설정의 Envoy 1.40.2(`use_remote_address: true`)를 컨테이너로 띄워 남긴 로그 3줄을 `block.Reader`로 읽어 위조한 XFF가 클라이언트로 나오지 않음을 홉 수 0에서 확인함. 홉 수 1 이상은 합성 로그로만 확인함
- `block`, 합성 로그: 위조한 XFF, 홉 수 0·1·2, 잘못된 주소, 긴 줄, 창 경계를 `go test -race`로, `ParseLine`과 앞부분 위조를 CI의 fuzz 두 개(각 200,000번)로 확인함. Envoy 앞에 프록시를 둔 구성, 여러 XFF 헤더를 다르게 기록하는 다른 게이트웨이, 운영 로그는 확인하지 못함
- `propose block`: 합성 로그와 고정 시각으로 만료 없는 제안 거부, 허용 목록, 보호 대역, 위조 XFF, 로그 문자열 미포함, 재제안 간격, 하루 상한, 재시도의 같은 ID를 `go test -race`로 확인함. arm64 macOS에서 `accessgen` 로그에 두 번 실행해 제안 1건 뒤 `cooling_down` 1을 확인함
- `rules/block.yaml`의 문턱값, `gateway`, `ttl`, `never_block`은 가정값이나 예시. 오탐률, 운영 로그 크기의 실행 시간, 제안의 제출·승인·실행은 확인하지 못함
- `max_targets`를 넘은 대상은 알림이 없어 제안하지 않음. 요청이 많은 대상이 상한만큼 계속 남으면 그 아래 대상은 제안되지 않음
- 폴더 표의 `계획` 항목은 코드가 없어 검증을 돌리지 못함
- `opsboard report`: 합성 span과 고정 후보·이슈 목록으로 골든 출력, 병합 p50, 보관 기간 뒤의 비교, 다시 실행의 같은 Score id를 `go test -race`로 확인함. 실제 1주 보고는 운영 자료와 이슈 목록 파일이 없어 하지 못함. `ops-board.issues.v1`을 만드는 쪽은 아직 없음
- `block-report`: 고정 기록 파일과 합성 제안으로 골든 출력, 서울 시간대의 주 경계, 만료 경계, 승인·실행 분류, 낡거나 빠진 기록의 거부, 중복 키와 알림 저장소가 아닌 파일의 거부를 `go test -race`로 확인함. 실제 적용 기록으로 만든 보고는 #16과 bot-loop/bot-guard#20이 없어 하지 못함. 게이트웨이 규칙 목록의 실제 형식도 확인하지 못함
