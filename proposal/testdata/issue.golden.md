## 배경

- 규칙: `slow-p50`
- 엔드포인트: `endpoint:demo-shop/GET /orders/{id}`
- 값: p50 500ms 이상인 날 9일
- 처음 본 날: `2026-12-01`
- 마지막 본 날: `2026-12-21`
- 되돌아온 횟수: 1

## 근거

- 표본 trace `0af7651916cd43dd8448eb211c80319c`: `2026-12-21`, 612.5ms, 일부만 받은 trace
  - 임계 경로: `orders` `GET /stock/{id}` → `inventory`, span 6개, 직접 시간 372.9ms
  - 순차 호출: `orders` `GET /stock/{id}`, 6회, 합 372.9ms, 임계 경로 위

## 할 일

-

## 완료 조건

- 업무 시간대 p50이 500ms 아래

## 후보 지문

`4de08892912d17f248c80fa27576976825c1f4e3005e24b45994bc45bab40684`
