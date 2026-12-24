# SpliceCache

**Compute once. Reuse the parts.** 한 번 계산하고, 부분을 다시 씁니다.

SpliceCache는 질문을 재사용할 수 있는 작업으로 나누고, 공유되는 조건을
검증한 뒤, 바뀐 부분만 계산하는 독립 실행형 캐시 서버입니다.

<p align="center"><img src="docs/images/reuse.ko.svg" alt="질문 네 개를 조각으로 나누고, 뒤의 질문이 앞에서 계산한 조각을 재사용하는 모습" width="900"></p>

[웹사이트](https://snclabs.github.io/splice-cache/) · [English README](README.md)

질문 하나에 답 하나를 저장하는 캐시는 질문의 단어 하나만 달라져도 적중하지
못합니다. SpliceCache는 질문을 이루는 독립적인 결과를 따로 저장합니다. 나중에
들어온 질문이 그 결과 일부를 필요로 하면 그대로 재사용하고 나머지만
계산합니다. 원본 데이터의 행 하나가 바뀌면 그 행을 읽은 결과만 제거합니다.

- Go 표준 라이브러리만으로 작성했습니다. 외부 모듈은 없습니다.
- 정적 바이너리 두 개(`splicecache-server`, `splicecache-cli`)를 Linux, macOS,
  Windows의 amd64와 arm64용으로 빌드합니다.
- HTTP JSON API(포트 7410), 명령줄·스크립트 클라이언트를 위한 선택적 RESP2
  리스너(7411), 상태 확인·메트릭·관리 기능을 제공하는 진단 리스너(7412)가
  있습니다.

| 모드 | 저장소 | 인증 | 용도 |
|---|---|---|---|
| `demo` | 프로세스 메모리. 아무것도 영속화하지 않음 | 필요 없음 | 체험용. 내장 규칙과 가상의 가격 카탈로그 사용 |
| `standard` | 스토어 서버 | 필수 | 영속화, 여러 서버 프로세스가 하나의 스토어 공유, 임베딩 서비스와 모델 엔진은 선택 |
| `full` | 스토어 서버 | 필수 | standard에 더해, 접두부 재사용을 시작 시점에 검증한 모델 엔진 |

스토어 서버는 RESP2로 통신하고 서버 측 스크립트와 추가 전용 파일(append-only
file)을 지원하는 외부 키-값 서버를 가리킵니다. 단일 서버나 클러스터를 쓸 수 있습니다.

## 이런 곳에 잘 맞습니다

여러 질문이 같은 작은 답들로 이루어지고, 그 답이 의존하는 데이터가 가끔씩
바뀌는 경우에 효과가 큽니다.

| 활용 사례 | 재사용되는 것 | 재사용해도 안전한 이유 |
|---|---|---|
| **비용·견적 도우미** — 지역·상품·요금제별 단가 | 수량·기간별 각 항목의 금액 | 결과마다 읽은 단가 행의 버전이 키에 들어 있어, 단가가 바뀌면 해당 항목만 다시 계산합니다 |
| **사용량·지출 문의** — 요금표와 계약 기준 | 서비스별·기간별 금액(여러 질문이 다르게 조합) | 합계·차이·순위는 질문마다 새로 조립하고, 다른 질문의 결과를 그대로 꺼내 쓰지 않습니다 |
| **문서 비교** — 장애 보고서, 정책, 계약서 | 문서·버전마다 한 번 추출한 근거 | 인용문은 출처 문서 버전과 대조하고, 한 문서를 고치면 그 문서의 근거만 무효화됩니다 |
| **고객지원·사내 지식 봇** — 반복되는 하위 질문 | 표현만 다른 같은 하위 질문의 답 | 비슷한 표현은 후보일 뿐이며, 숫자·부정·시점·대상·관점과 선언한 동의어까지 일치해야 재사용합니다 |
| **에이전트의 읽기 전용 도구 호출** — 조회·계산·보고서 | 도구·인자·원본 버전별 결과 | 외부 상태를 바꾸는 작업은 설계상 재사용 대상에서 빠집니다 |
| **긴 공통 문맥을 쓰는 모델 서빙** | 같은 지시·문서에 대해 엔진이 계산한 프롬프트 접두부 | 테넌트 범위와 모델 빌드별로 격리하고, 엔진이 보고한 경우에만 재사용으로 표시합니다 *(실제 엔진 검증 전)* |

추가 코드 없이 지금 되는 것: 내장 규칙으로 카탈로그 기반 가격 질문
(`service_cost`)에 답하고, 등록된 문서들의 근거를 비교합니다(`doc_evidence`).
자유 형식 질문과 하위 질문 분해는 모델 엔진 설정이 필요합니다(`llm_answer`,
모델이 쓴 계획). 다른 분야는 실행기와 검증 규칙을 갖춘 연산을 등록해서
추가합니다.

창작처럼 반복되는 부분이 없는 일회성 생성, 버전을 추적할 수 없는 데이터,
부작용이 있는 작업, 범용 키-값 저장소 용도로는 **맞지 않습니다**.

## 현재 상태

버전 0.1.0입니다. 릴리스, 아카이브, 컨테이너 이미지는 아직 배포하지
않았으므로 소스에서 빌드해야 합니다. 배포 여부는 저장소 소유자가 결정합니다.

아래 표는 [docs/evidence/acceptance.md](docs/evidence/acceptance.md)를 요약한
것입니다. 해당 문서에는 검사마다 무엇을 실행했고 어떤 결과가 나왔는지 적혀
있습니다. 모든 검사는 Linux x86-64 호스트 한 대에서 실행했습니다.

| 영역 | 결과 |
|---|---|
| 실제 바이너리로 데모 모드 실행: 시작, 질문, 종료, 재시작, 포트 충돌 (T01) | Linux x86-64에서 검증했고, CI의 smoke 작업으로 Linux, macOS, Windows 러너에서도 검증했습니다 (Windows PowerShell 5.1과 PowerShell 7) |
| HTTP, RESP2, CLI에서 같은 답과 같은 권한 판정 (T02) | 검증 |
| 요청 간 부분 재사용 (T03). 질문 사이에 조건이 새지 않고, 필요하면 되묻는 질문을 반환 (T05) | 검증 |
| 문서별 근거 추출 (T04) | 내장 추출기로 검증했습니다. 모델 기반 추출은 **미실행**입니다 |
| 유사도로 후보를 찾은 뒤 조건 검사 (T06) | 내장 어휘 임베더로 동작 원리를 검증했습니다. 이 임베더는 표현을 바꾼 문장은 알아보지만 동의어는 알아보지 못합니다. 임베딩 서비스로는 **미실행**입니다 |
| 행 단위 무효화 (T07). 늦게 도착한 결과는 게시하지 않음 (T08) | 검증 |
| 서버와 스토어 서버를 모두 재시작한 뒤의 영속성 (T09) | 실제 스토어 서버로 검증했습니다. 프로세스 강제 종료만 시험했고, 호스트 장애나 정전은 시험하지 않았습니다 |
| 두 서버에 동시에 들어온 요청을 한 번만 계산 (T10) | 테스트 프로세스 하나 안의 서버 인스턴스 두 개로 검증했고, 스토어 서버 하나를 함께 쓰는 서버 프로세스 두 개로도 검증했습니다 (`scripts/e2e-two-servers.sh`) |
| 테넌트, 접근 그룹, 네임스페이스 간 격리 (T11) | 검증 |
| 실제 엔진에서의 모델 접두부 재사용 (T12, T13, 기능 F10) | **미실행**입니다. 구현되어 있으나 스크립트로 만든 대역으로만 실행했습니다 |
| 용량 한도, 인덱스 재구축, 백업 복원 (T14). 취소, 스트리밍, 설정 재적용, 종료 (T15) | 검증 |
| 혼합 부하 측정 (T16) | 실행하고 결과 전체를 기록했습니다. 데모 워크로드에서는 지연 시간 단축이 관찰되지 않았습니다 |
| 레이스 검출기 | Linux에서 검증했습니다 (`docs/evidence/race.log`) |
| 컨테이너 이미지 빌드, 데모 실행, 헬스 체크. PowerShell 스크립트 | CI 러너에서 검증했습니다 |
| Compose, Helm 설치와 Kubernetes 동작, launchd 스크립트 | **미실행**입니다. `helm lint`, `helm template`, `kubectl kustomize`는 통과합니다 |

접두부 재사용을 실제 엔진에서 확인한 증거가 없으므로 이 빌드는 완성된 "full"
릴리스가 아닙니다. 검증 범위는 데모 모드와 standard 모드입니다.

## 빠른 시작

Go 1.25 이상이 필요합니다(이 문서의 결과는 Go 1.27.5로 빌드하고 시험한
것입니다). 저장소를 체크아웃한 디렉터리에서 실행합니다.

```sh
sh scripts/build.sh                        # writes dist/<os>-<arch>/, for example dist/linux-amd64/
export PATH="$PWD/dist/linux-amd64:$PATH"
splicecache-server --mode demo
```

데모 서버는 127.0.0.1에서만 수신하고, 설정이 필요 없으며, 모델을 호출하지
않고, 디스크에 아무것도 저장하지 않습니다. 가격은 가상의 값입니다. 두 번째
터미널에서 다음을 실행합니다.

```sh
splicecache-cli ping
splicecache-cli ask "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?" --explain
splicecache-cli ask "서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?" --explain
splicecache-cli ask "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?" --explain
```

실제 실행 결과입니다(질문 A, B, C 순서이며 `work`, `model` 줄과 일부 `entry`
줄은 생략했습니다).

```text
PONG

Alpha 10,000원, Beta 20,000원이며 합계는 30,000원입니다.

request  req_2f7443c82   (0.117 ms)
cache    miss: reused 0, computed 2, joined 0 of 2 cacheable results
nodes
  n1     Alpha          compute    no_entry           demo/alpha/v1
  n2     Beta           compute    no_entry           demo/beta/v1
  out    each and total aggregate                     <- n1, n2

Gamma가 Alpha보다 20,000원 더 비쌉니다.

request  req_2f7443c83   (0.15 ms)
cache    partial: reused 1, computed 1, joined 0 of 2 cacheable results
nodes
  n1     Gamma          compute    no_entry           demo/gamma/v1
  n2     Alpha          reuse      exact              demo/alpha/v1
         entry 21dc7de67529ce8c064359ce9298d8998e4533c2b009be0cfe3daa4e911e5aac
  out    difference     aggregate                     <- n1, n2

합계는 50,000원입니다.

request  req_2f7443c84   (0.065 ms)
cache    full: reused 2, computed 0, joined 0 of 2 cacheable results
nodes
  n1     Beta           reuse      exact              demo/beta/v1
  n2     Gamma          reuse      exact              demo/gamma/v1
  out    total          aggregate                     <- n1, n2
```

질문 C는 처음 들어온 질문인데도 새로 계산한 결과가 없습니다. Beta는 A에서,
Gamma는 B에서 저장한 결과를 가져왔고 덧셈만 수행했습니다.

같은 서버에 실행해 볼 수 있는 명령입니다(ID는 직접 실행해서 출력된 값을
사용합니다).

```sh
splicecache-cli explain REQUEST_ID         # the stored record of a past request
splicecache-cli cache inspect ENTRY_ID     # arguments, value, source revision, validity
splicecache-cli stats
splicecache-cli doctor
splicecache-cli shutdown --grace 5s
```

`splicecache-cli --help`는 모든 명령과 종료 코드를 보여 줍니다.
[examples/](examples/README.md)에는 같은 호출을 curl, Python, Java로 작성한
예제와 `--catalog`로 불러올 수 있는 작은 카탈로그 예제가 있습니다.

## HTTP와 RESP

```sh
curl -sS -X POST http://127.0.0.1:7410/v1/ask -H 'Content-Type: application/json' \
  -d '{"query":"서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?","explain":true}'
```

```json
{"request_id":"req_2f7443c8114","trace_id":"req_2f7443c8114","answer":"합계는 50,000원입니다.",
 "data":{"currency":"KRW","items":[{"amount":20000,"label":"Beta"},{"amount":30000,"label":"Gamma"}],"total":50000},
 "cache":{"status":"full","mode":"normal","eligible":2,"reused":2,"computed":0,"joined":0,"response_reused":true},
 "work":{...},"model_cache":{...},"nodes":[...],"elapsed_ms":0.024}
```

`POST /v1/ask`와 `POST /v1/plan`의 요청 필드는 `query`(필수), `namespace`,
`conversation_id`, `context_ref`, `response_format`(`text`, `table`, `json`),
`deadline_ms`, `explain`, `stream`, `cache`, `ttl_s`입니다. 알 수 없는 필드는
거부합니다. `"stream": true`로 요청하면 응답이 서버 전송 이벤트(`accepted`,
`planned`, `progress`, 마지막에 `final` 또는 `error`)로 전달되며, 답은 `final`
이벤트에만 들어 있습니다. API 전체는 [api/openapi.yaml](api/openapi.yaml)에
기술되어 있습니다.

| 리스너 | 경로 |
|---|---|
| API, 7410 | `POST /v1/ask`, `POST /v1/plan`, `GET /v1/requests/{id}/explain`, `GET /v1/entries/{id}`, `GET /v1/info`, `GET /v1/ping`, `GET /v1/stats`, `GET /v1/slowlog` |
| 진단, 7412 | `GET /livez`, `GET /readyz`, `GET /metrics`(토큰 불필요), 그리고 `/admin/v1/*`: 무효화 미리보기와 적용, 소스, 인덱스 재구축, doctor, sweep, 설정 검사와 재적용, 종료 |

RESP2 리스너는 켜야만 동작합니다(`--resp-port 7411` 또는 `resp.enabled`).
`AUTH`, `PING`, `QUIT`, `SPLICE.ASK`, `SPLICE.STATS`, `SPLICE.EXPLAIN` 여섯
명령만 받고, 그 밖의 명령에는 오류로 응답합니다. `splicecache-cli raw`는 이
리스너에 명령 하나를 보냅니다.

```sh
splicecache-cli raw PING
splicecache-cli raw SPLICE.ASK "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?"
splicecache-cli raw GET foo
```

```text
PONG
{"request_id":"req_2f7443c811",...,"answer":"합계는 50,000원입니다.",...,"cache":{"status":"full",...},...}
splicecache-cli: ERR unknown command 'GET'. This listener accepts only AUTH, PING, QUIT, SPLICE.ASK, SPLICE.STATS, SPLICE.EXPLAIN.
```

## 질문을 나누는 방식

`splicecache-cli plan`은 아무것도 계산하거나 저장하지 않고 계획만 보여
줍니다.

```text
planner rules, output out, planner calls 0
  n1     service_cost       {"count":1,"minutes":6000,"region":"seoul","service":"alpha"}
  n2     service_cost       {"count":1,"minutes":6000,"region":"seoul","service":"beta"}
  out    each_and_total     {} <- n1, n2
reads   price/seoul/alpha, price/seoul/beta
nothing was computed or stored
```

- **계획.** 질문은 등록된 연산으로 이루어진 그래프가 됩니다. 독립적인
  결과(`service_cost`, `doc_evidence`, `llm_answer`)는 저장하고, 합계·차이·
  순위·비교는 요청마다 다시 조립합니다.
- **키.** 결과는 그 의미를 바꾸는 요소에서 유도한 키로 저장합니다. 스코프,
  연산과 그 버전, 정규화한 인자, 읽은 소스 각각의 리비전과 내용 다이제스트,
  바탕이 된 결과의 다이제스트, 그리고 모델이 작성한 결과라면 모델 빌드와
  프롬프트·생성 설정의 지문(fingerprint)이 키를 이룹니다. 질문의 표현은 키에 들어가지 않습니다. 그래서 B의 "알파"가 A에서
  "Alpha"로 저장한 결과를 찾아냅니다.
- **무효화.** 가격 행과 문서는 각각 자기 리비전을 가집니다.
  `splicecache-cli source set price/seoul/alpha --file new.json`은 그 행을
  읽은 결과만 제거합니다. 그 뒤 A는 Alpha만 다시 계산하고 Beta는 재사용하며,
  C는 영향을 받지 않습니다. `invalidate --source ID --dry-run`으로 무효화의
  영향을 미리 보고 `invalidate --apply PLAN_ID`로 적용합니다.
- **유사도는 후보만 추천합니다.** 정확한 키가 없으면 표현이 비슷한 저장
  결과를 후보로 올릴 수 있습니다. 후보는 `semantic.min_similarity`(기본값
  0.82) 이상이고 답을 바꾸는 조건(숫자, 부정, 시간, 대상, 관점, 방향, 나머지
  내용어)이 모두 일치할 때만 재사용합니다. 그렇지 않으면 거부 사유를 기록하고
  새로 계산합니다. 정책 파일에 선언한 동의어는 같은 단어로 취급합니다.
- **추측하지 않습니다.** 조건이 빠진 질문에는 사용자에게 되물을 `question`을
  담아 HTTP 422 `NEEDS_CLARIFICATION`으로 응답하고 아무것도 저장하지
  않습니다. `ask "Alpha 한 대를 100시간 쓰면 얼마야?"`의 응답은 "Alpha의
  지역이 없습니다. 어느 지역 기준인지 알려주세요."입니다.
- **캐시 모드.** `normal`, `only`(저장된 결과만 사용, 없으면 409),
  `bypass`(모두 계산하고 저장하지 않음), `refresh`(다시 계산해 저장)가
  있습니다. `bypass`와 `refresh`는 operator 역할이 필요합니다.

모델 엔진이 없으면 내장 규칙이 카탈로그 서비스의 비용 질문(한국어와 영어)과
등록된 문서에서 인용하는 근거 질문을 처리합니다. 그 밖의 질문은 422
`UNSUPPORTED_QUERY`로 거부합니다.

## 구조

<p align="center"><img src="docs/images/architecture.ko.svg" alt="클라이언트, 리스너, 실행기 단계, 결과 저장소, 엔진, 운영 도구" width="900"></p>

모든 접속 방식은 하나의 실행기를 거칩니다. 질문은 등록된 연산의 계획이 되고,
각 조각은 의미와 읽은 원본 버전으로 만든 키를 받습니다. 저장된 조각은 한 번에
조회하고, 비슷한 조각은 조건 재검증을 통과해야 쓰며, 없는 조각은 한 번만
계산합니다(이 서버나 다른 서버에서 진행 중인 계산에는 합류). 답은 이번 질문에
맞게 조립합니다. 자세한 내용: [docs/architecture.md](docs/architecture.md).

<p align="center"><img src="docs/images/invalidation.ko.svg" alt="바뀐 단가 행을 읽은 조각과 답변만 다시 계산하는 모습" width="900"></p>

<p align="center"><img src="docs/images/deployment.ko.svg" alt="실행 파일 하나, Compose 서버 한 대, Kubernetes 세 가지 실행 형태" width="900"></p>

설계도는 `docs/images/generate.py`(Python 표준 라이브러리만 사용)로 만듭니다.

## 스토어 서버와 함께 실행(standard 모드), Kubernetes

```sh
splicecache-server init --profile standard --layout host --dir ./deploy
cd deploy
splicecache-server check --config ./splicecache.yaml --profile local
```

`init`은 설정 파일, 카탈로그, `store.conf`, Compose 파일, 새로 생성한 비밀
값(토큰, 스코프 비밀, 스토어 비밀번호), `NEXT-STEPS.txt`를 만듭니다. 비밀
파일은 소유자만 읽을 수 있습니다. `check`는 무엇이든 시작하기 전에 파일,
권한, 포트를 검사합니다. 이어서 생성된 설정으로 스토어 서버를 시작하고 서버를
실행합니다.

```sh
<store server> ./store.conf                # the binary of the store server you installed
splicecache-server --config ./splicecache.yaml
splicecache-cli --credentials-file secrets/admin_token doctor --strict
splicecache-cli --credentials-file secrets/reader_token ask "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
```

실제로 실행해 검증한 것은 이 호스트 구성입니다. `scripts/e2e-standard.sh`는
같은 과정을 처음부터 끝까지 반복하며(스토어 서버 바이너리는
`SPLICECACHE_TEST_STORE_SERVER`로 지정합니다), 두 프로세스의 재시작과 스토어
장애 상황도 포함합니다. Docker Compose를 쓰려면 `--layout host`를 빼고 `.env`에
이미지를 지정한 뒤 `docker compose --profile standard up -d --wait`를
실행합니다. 배포된 이미지는 없으며 스토어 서버 이미지에는 일부러 기본값을
두지 않았습니다. 이 경로는 작성 호스트에서 실행하지 못했습니다. 전체 배포
방법은 [docs/operations/deployment.md](docs/operations/deployment.md)를
참고하십시오.

**Kubernetes.** Helm 차트([deploy/helm/splicecache](deploy/helm/splicecache/README.md))와
Kustomize용 매니페스트([deploy/kubernetes](deploy/kubernetes/README.md))를
제공합니다. 둘 다 렌더링(`helm lint`, `helm template`, `kubectl kustomize`)만
확인했고 클러스터에 설치해 보지는 않았습니다. 레플리카를 둘 이상 두려면
스토어 서버가 필요합니다.

## 자원 한도

`resources.max_memory: auto`는 컨테이너 메모리 한도의 90%를 따르고,
`cpu_threads: 0`은 프로세스에 허용된 CPU를 모두 사용합니다. 요청마다 질문
크기, 본문 크기, 계획 크기, 시간에 한도가 있고, 테넌트와 네임스페이스마다
동시 실행 수, 요청률, 저장 바이트 수, 저장 항목 수에 한도가 있습니다. 스토어
서버를 쓰면 테넌트 한도는 모든 서버에 걸쳐 적용됩니다. 네임스페이스가 예산에
도달하면 가치가 가장 낮은 항목을 지워 자리를 만들고, 그래도 들어가지 않는
결과는 답만 반환하고 저장하지 않습니다. 모든 한도와 한도에 도달했을 때의 상태
코드·거부 사유는
[docs/operations/resource-limits.md](docs/operations/resource-limits.md)에
정리되어 있습니다.

## 보안 모델

- **역할.** `reader`는 질문하고 조회합니다. `operator`는 추가로 무효화를 미리
  보고, doctor를 실행하고, 캐시를 우회할 수 있습니다. `admin`은 추가로
  무효화를 적용하고, 소스를 변경하고, 설정을 재적용하고, 서버를 종료할 수
  있습니다.
- **스코프.** 테넌트, 접근 그룹, 네임스페이스는 요청이 아니라 서버의 자격
  증명 기록에서 가져옵니다. 이 값들과 서버 비밀로 스코프를 만들고 모든 키를
  스코프에서 유도하므로, 한 스코프는 다른 스코프가 저장한 것을 읽거나
  나열하거나 존재 여부를 알아낼 수 없습니다.
- **비밀은 파일로 관리합니다.** 자격 증명 파일에는 토큰이 아니라 다이제스트가
  들어 있습니다. 서버는 다른 사용자가 읽을 수 있는 비밀 파일을 거부합니다.
  파일에서 한 줄을 지우면 재시작 없이 몇 초 안에 그 자격 증명이 무효가
  됩니다.
- **로그.** `observability.log_raw_queries`를 켜지 않는 한 질문 본문은 로그나
  요청 기록에 남지 않습니다.
- `/metrics`는 토큰 없이 제공됩니다. TLS는 리스너별로 켭니다(API 인증서,
  `server.admin_tls`, `resp.tls`). 암호화하지 않은 7411, 7412 포트는 루프백이나
  사설 네트워크에만 두십시오.

자세한 내용은 [docs/operations/security.md](docs/operations/security.md)에
있습니다. 취약점 신고 방법은 [SECURITY.md](SECURITY.md)를 참고하십시오.

## 모델 접두부 재사용 검증

full 모드에서는 chat-completions 형식으로 통신하는 모델 엔진이 결과를 만들 수
있습니다. 이때 엔진은 계산해 둔 프롬프트 접두부를 한 스코프 안에서는
재사용하고 스코프 사이에서는 절대 재사용하지 않아야 합니다. 설정 플래그는
증거가 아니므로 `splicecache-cli doctor --strict`가 실행 중인 엔진에서 직접
측정합니다. 새 격리 경계에서 질문 하나, 같은 경계에서 두 번째 질문, 다른
경계에서 두 번째 질문을 다시 보내고, 재사용된 토큰 수가 차례로 0, 양수, 0이며
답이 모두 맞아야 합니다.

| 판정 | 의미 |
|---|---|
| `PASS` | 경계 안에서는 재사용, 경계 사이에서는 재사용 없음, 답이 모두 정확 |
| `UNKNOWN` | 엔진이 요청별 재사용 토큰 수도 접두부 카운터도 보고하지 않아 결론을 내릴 수 없음 |
| `FAIL` | 첫 사용에서 재사용이 보고됨, 경계 안에서 재사용 없음, 경계를 넘는 재사용, 틀린 답, 또는 격리 경계를 받지 않는 엔진 |

full 모드의 서버는 판정이 `PASS`가 될 때까지 준비 상태가 되지 않습니다.
**이 검사는 실제 엔진에서 한 번도 실행하지 못했습니다.** 프로브는 스크립트로
만든 대역으로만 실행했습니다(T12, T13, F10은 `NOT_RUN`).

## 측정한 조회 처리량

[bench/results/lookup-throughput.md](bench/results/lookup-throughput.md)의
결과입니다. 결과가 모두 저장된 질문을 RESP2 리스너에 `SPLICE.ASK`로 반복해서
보냈고, 서버는 요청마다 세대, 소스 리비전, 답을 이루는 모든 항목을 다시
검증합니다. 데모 모드(프로세스 내 저장소), Linux x86-64, 논리 CPU 20개,
부하 생성기(`bench/respbench`)는 같은 장비에서 루프백으로 실행, 응답 522바이트,
실행당 400,000건, 5회 중앙값입니다.

| 연결 수 | 파이프라인 | 초당 요청 수 | p50 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|
| 1 | 1 | 92,842 | 0.008 | 0.030 |
| 10 | 1 | 414,178 | 0.022 | 0.056 |
| 50 | 1 | 957,448 | 0.035 | 0.239 |
| 200 | 1 | 1,456,202 | 0.104 | 0.772 |
| 50 | 16 | 5,923,974 | 0.090 | 0.865 |
| 200 | 16 | 6,106,027 | 0.322 | 3.600 |

- 부하 생성기가 서버와 같은 장비를 썼으므로, 동시 연결이 많은 행은
  클라이언트 쪽 한계의 영향도 받습니다.
- 이 수치는 Linux에서 프로세스 내 저장소를 쓰는 RESP2 리스너에 해당합니다.
  HTTP 인터페이스, 질문을 처음 받는 경우, `read_consistency: strict`로 스토어
  서버를 쓰는 경우(요청마다 스토어와 왕복 한 번이 필요), Linux가 아닌
  플랫폼(연결마다 고루틴 하나를 사용)에는 적용되지 않습니다.
- HTTP([bench/results/mixed-load.md](bench/results/mixed-load.md), 요청
  2,000건, 클라이언트 8개)에서는 중앙값이 0.23~0.32 ms였습니다. 조건이 완전히
  겹칠 때 계산 횟수는 3,947회에서 38회로 줄었고 실패는 없었지만, 지연 시간이
  측정 가능한 만큼 줄지는 않았습니다. 데모 계산이 매우 가볍기 때문이며, 겹침이
  적을 때는 일반 경로가 조금 더 느립니다. 모델 호출처럼 비용이 큰 계산에서의
  절감 효과는 측정하지 않았습니다.

## 운영

[배포](docs/operations/deployment.md) · [설정](docs/operations/configuration.md) ·
[자원 한도](docs/operations/resource-limits.md) · [보안](docs/operations/security.md) ·
[백업과 복원](docs/operations/backup-restore.md) · [장애 대응](docs/operations/incident-response.md) ·
[오프라인 설치](docs/operations/offline-install.md) · [버전 정책](docs/operations/versioning.md) ·
[모니터링](deploy/observability/README.md)

운영 문서는 영어로 작성되어 있습니다. 모든 키에 주석을 단 설정 예시는
[configs/splicecache.example.yaml](configs/splicecache.example.yaml)에
있습니다. `observability.verify_sample_rate: N`을 설정하면 N개 요청 중 하나가
재사용한 결정적 결과를 다시 계산해 저장된 값과 비교합니다. 값이 다르면
집계하고(`splicecache_reuse_verified_total`), 로그에 남기고, 새로 계산한 값을
사용합니다. 릴리스 버전은 `VERSION` 파일에 있으며, 릴리스 간 호환성은 별도의
계약 버전(HTTP API `v1`, 설정 스키마 1, 데이터 스키마 1)으로 판단합니다.
[버전 정책](docs/operations/versioning.md)과 [CHANGELOG.md](CHANGELOG.md)를
참고하십시오.

## 저장소 구성

`cmd/` 두 명령 · `internal/` 구현 · `api/` OpenAPI 기술 · `configs/` 설정
예시 · `examples/` curl, Python, Java, RESP 예제와 카탈로그 · `deploy/`
Compose 안내, systemd, launchd, Windows 스크립트, Helm 차트, Kustomize
매니페스트, 모니터링 · `scripts/` 빌드, 패키징, 스모크·종단 간 테스트, 버전
검사 · `bench/` 부하 생성기, 조회 벤치마크와 결과 · `docs/` 아키텍처, 결정
기록, 운영 가이드, 인수 기록. [CONTRIBUTING.md](CONTRIBUTING.md),
[ROADMAP.md](ROADMAP.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)도
참고하십시오.

## 라이선스

Apache License 2.0입니다. [LICENSE](LICENSE)와 [NOTICE](NOTICE)를 참고하십시오.
