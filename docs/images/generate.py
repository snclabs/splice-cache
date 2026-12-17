#!/usr/bin/env python3
"""Generates the README diagrams of SpliceCache as SVG, in English and Korean."""
import os
import sys
from xml.sax.saxutils import escape

OUT = sys.argv[1]

FONT = ("Inter, 'Segoe UI', 'Helvetica Neue', Arial, 'Apple SD Gothic Neo', "
        "'Malgun Gothic', 'Noto Sans KR', 'Noto Sans CJK KR', sans-serif")
MONO = "'JetBrains Mono', 'SFMono-Regular', Consolas, 'Liberation Mono', monospace"

C = {
    "bg": "#ffffff", "frame": "#e2e8f0", "ink": "#0f172a", "muted": "#64748b", "faint": "#94a3b8",
    "line": "#cbd5e1", "panel": "#f8fafc",
    "indigo": "#4f46e5", "indigo_soft": "#eef2ff", "indigo_line": "#c7d2fe",
    "teal": "#0d9488", "teal_soft": "#f0fdfa", "teal_line": "#99f6e4",
    "rose": "#e11d48", "rose_soft": "#fff1f2", "rose_line": "#fecdd3",
    "amber": "#b45309", "amber_soft": "#fffbeb", "amber_line": "#fde68a",
    "slate_soft": "#f1f5f9",
}


class SVG:
    def __init__(self, w, h, title):
        self.w, self.h, self.parts = w, h, []
        self.title = title

    def add(self, s):
        self.parts.append(s)

    def rect(self, x, y, w, h, fill, stroke=None, r=12, sw=1.2, dash=None, opacity=None):
        a = f' stroke="{stroke}" stroke-width="{sw}"' if stroke else ""
        if dash:
            a += f' stroke-dasharray="{dash}"'
        if opacity is not None:
            a += f' opacity="{opacity}"'
        self.add(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="{r}" fill="{fill}"{a}/>')

    def text(self, x, y, s, size=14, weight=400, fill=None, anchor="start", family=None, italic=False):
        fill = fill or C["ink"]
        fam = family or FONT
        st = ' font-style="italic"' if italic else ""
        self.add(f'<text x="{x}" y="{y}" font-family="{fam}" font-size="{size}" font-weight="{weight}" '
                 f'fill="{fill}" text-anchor="{anchor}"{st}>{escape(s)}</text>')

    def line(self, x1, y1, x2, y2, stroke=None, sw=1.6, arrow=True, dash=None, color_id="ink"):
        stroke = stroke or C["faint"]
        a = f' marker-end="url(#arrow-{color_id})"' if arrow else ""
        d = f' stroke-dasharray="{dash}"' if dash else ""
        self.add(f'<line x1="{x1}" y1="{y1}" x2="{x2}" y2="{y2}" stroke="{stroke}" stroke-width="{sw}"{d}{a}/>')

    def path(self, d, stroke, sw=1.6, arrow=True, color_id="ink", dash=None):
        a = f' marker-end="url(#arrow-{color_id})"' if arrow else ""
        ds = f' stroke-dasharray="{dash}"' if dash else ""
        self.add(f'<path d="{d}" fill="none" stroke="{stroke}" stroke-width="{sw}" stroke-linecap="round"{ds}{a}/>')

    def circle(self, x, y, r, fill, stroke=None):
        a = f' stroke="{stroke}" stroke-width="1.2"' if stroke else ""
        self.add(f'<circle cx="{x}" cy="{y}" r="{r}" fill="{fill}"{a}/>')

    def render(self):
        markers = "".join(
            f'<marker id="arrow-{k}" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">'
            f'<path d="M0,0 L10,5 L0,10 z" fill="{v}"/></marker>'
            for k, v in {"ink": C["faint"], "indigo": C["indigo"], "teal": C["teal"], "rose": C["rose"], "amber": C["amber"]}.items())
        head = (f'<svg xmlns="http://www.w3.org/2000/svg" width="{self.w}" height="{self.h}" viewBox="0 0 {self.w} {self.h}" '
                f'role="img" aria-label="{escape(self.title)}">'
                f'<title>{escape(self.title)}</title><defs>{markers}'
                f'<filter id="shadow" x="-5%" y="-5%" width="110%" height="120%"><feDropShadow dx="0" dy="1.5" stdDeviation="2" '
                f'flood-color="#0f172a" flood-opacity="0.08"/></filter></defs>'
                f'<rect x="0.5" y="0.5" width="{self.w - 1}" height="{self.h - 1}" rx="18" fill="{C["bg"]}" stroke="{C["frame"]}"/>')
        return head + "".join(self.parts) + "</svg>\n"


def header(s, title, subtitle):
    s.text(36, 52, title, 22, 700)
    s.text(36, 78, subtitle, 14, 400, C["muted"])


def chip(s, x, y, w, h, label, sub, tone):
    fill, line, ink = {
        "indigo": (C["indigo_soft"], C["indigo_line"], C["indigo"]),
        "teal": (C["teal_soft"], C["teal_line"], C["teal"]),
        "rose": (C["rose_soft"], C["rose_line"], C["rose"]),
        "amber": (C["amber_soft"], C["amber_line"], C["amber"]),
        "slate": (C["panel"], C["line"], C["ink"]),
    }[tone]
    s.rect(x, y, w, h, fill, line, r=10)
    if sub:
        s.text(x + w / 2, y + h / 2 - 3, label, 13.5, 650, ink, "middle")
        s.text(x + w / 2, y + h / 2 + 15, sub, 11.5, 400, C["muted"], "middle")
    else:
        s.text(x + w / 2, y + h / 2 + 5, label, 13.5, 650, ink, "middle")


# ---------------------------------------------------------------- 1. reuse ---

def reuse(lang):
    t = {
        "en": dict(
            title="Compute once. Reuse the parts.",
            sub="Four questions from an empty cache: each splits into parts, and later questions reuse earlier parts.",
            q="Question", new="Computed now", parts=["Alpha · 100 h", "Beta · 100 h", "Gamma · 100 h", "Alpha · 150 h"],
            rows=[("A", "Alpha and Beta, 100 h each — each and total", "10,000 + 20,000 = 30,000"),
                  ("B", "Gamma or Alpha, 100 h — which costs more?", "Gamma, by 20,000"),
                  ("C", "Beta and Gamma, 100 h each — total", "50,000 — nothing computed"),
                  ("D", "Beta 100 h and Alpha 150 h — total", "35,000")],
            comp="computed", reused="reused",
            legend=["computed now", "reused from an earlier question"],
            foot="Only the parts are stored. Totals, differences and rankings are put together for each question, so a part serves many questions."),
        "ko": dict(
            title="한 번 계산하고, 조각을 다시 씁니다",
            sub="빈 캐시에서 질문 네 개: 질문을 조각으로 나누고, 뒤의 질문은 앞에서 계산한 조각을 다시 씁니다.",
            q="질문", new="새 계산", parts=["Alpha · 100시간", "Beta · 100시간", "Gamma · 100시간", "Alpha · 150시간"],
            rows=[("A", "Alpha와 Beta 각 100시간 — 각각과 합계", "10,000 + 20,000 = 30,000원"),
                  ("B", "Gamma와 Alpha 100시간 — 어느 쪽이 비싼가", "Gamma가 20,000원 더 비쌈"),
                  ("C", "Beta와 Gamma 각 100시간 — 합계", "50,000원 — 새 계산 없음"),
                  ("D", "Beta 100시간, Alpha 150시간 — 합계", "35,000원")],
            comp="계산", reused="재사용",
            legend=["이번에 계산", "앞선 질문에서 재사용"],
            foot="저장하는 것은 조각뿐입니다. 합계·차이·순위는 질문마다 새로 조립하므로 한 조각이 여러 질문에 쓰입니다."),
    }[lang]
    s = SVG(1000, 520, t["title"])
    header(s, t["title"], t["sub"])
    grid = {"A": ["c", "c", "", ""], "B": ["r", "", "c", ""], "C": ["", "r", "r", ""], "D": ["", "r", "", "c"]}
    news = {"A": 2, "B": 1, "C": 0, "D": 1}
    x0, colw, qx, top, rowh = 408, 122, 36, 118, 74
    s.text(qx, top, t["q"], 12, 600, C["muted"])
    for i, p in enumerate(t["parts"]):
        s.text(x0 + i * colw + colw / 2, top, p, 12, 600, C["muted"], "middle")
    s.text(940, top, t["new"], 12, 600, C["muted"], "middle")
    for r, (key, q, ans) in enumerate(t["rows"]):
        y = top + 18 + r * rowh
        s.rect(24, y, 952, rowh - 10, C["panel"] if r % 2 == 0 else C["bg"], None, r=12)
        s.circle(52, y + 32, 15, C["ink"])
        s.text(52, y + 37, key, 14, 700, "#ffffff", "middle")
        s.text(78, y + 27, q, 14, 600)
        s.text(78, y + 48, ans, 12.5, 400, C["muted"])
        for i, kind in enumerate(grid[key]):
            cx = x0 + i * colw + 8
            if kind == "c":
                s.rect(cx, y + 14, colw - 16, 36, C["indigo"], None, r=9)
                s.text(cx + (colw - 16) / 2, y + 37, t["comp"], 13, 650, "#ffffff", "middle")
            elif kind == "r":
                s.rect(cx, y + 14, colw - 16, 36, C["teal_soft"], C["teal"], r=9, sw=1.4)
                s.text(cx + (colw - 16) / 2, y + 37, "↺ " + t["reused"], 13, 650, C["teal"], "middle")
            else:
                s.rect(cx + (colw - 16) / 2 - 3, y + 29, 6, 6, C["line"], None, r=3)
        n = news[key]
        s.text(940, y + 41, str(n), 26, 750, C["indigo"] if n else C["teal"], "middle")
    ly = 452
    s.rect(36, ly - 12, 16, 16, C["indigo"], None, r=4)
    s.text(60, ly + 1, t["legend"][0], 12.5, 500, C["muted"])
    s.rect(196 if lang == "en" else 170, ly - 12, 16, 16, C["teal_soft"], C["teal"], r=4)
    s.text(220 if lang == "en" else 194, ly + 1, t["legend"][1], 12.5, 500, C["muted"])
    s.text(36, ly + 34, t["foot"], 12.5, 400, C["muted"])
    return s


# --------------------------------------------------------- 2. architecture ---

def architecture(lang):
    t = {
        "en": dict(
            title="How SpliceCache is put together",
            sub="One executor behind every interface: the same plan, permission checks and counters whichever way a question arrives.",
            clients=["Applications · HTTP JSON", "splicecache-cli", "Scripts · RESP2"],
            listeners=[("API", ":7410 · TLS optional"), ("RESP2 listener", ":7411 · event loop · TLS optional"), ("Diagnostics", ":7412 · health · metrics · admin")],
            exec_title="Executor",
            steps=[("1  Plan", "rules or model,"), ("2  Key", "meaning, not"), ("3  Look up", "exact keys,"), ("4  Candidates", "similar, then"),
                   ("5  Compute once", "join or lease,"), ("6  Assemble", "totals, ranks,")],
            steps2=["validated", "wording", "batched", "condition check", "never twice", "evidence"],
            guards=["scope per tenant · group · namespace", "source revision in every key", "atomic, conditional publish", "limits · back-pressure"],
            engines="Engines (optional)", eng=[("Embedding service", "candidates by meaning"), ("Model engine", "prefix reuse, verified by probe")],
            stores="Result store", st=[("In-process", "demo · single server"), ("Store server", "persistent · shared"), ("Store cluster", "16384 slots · routed")],
            ops="Operators", opsl=["doctor · stats · slowlog", "invalidate: preview → apply", "audit trail · metrics"]),
        "ko": dict(
            title="SpliceCache 구성",
            sub="모든 접속 방식이 하나의 실행기를 거칩니다. 어떤 경로로 질문이 와도 계획·권한 검사·지표가 같습니다.",
            clients=["애플리케이션 · HTTP JSON", "splicecache-cli", "스크립트 · RESP2"],
            listeners=[("API", ":7410 · TLS 선택"), ("RESP2 리스너", ":7411 · 이벤트 루프 · TLS 선택"), ("진단", ":7412 · 상태 · 지표 · 관리")],
            exec_title="실행기",
            steps=[("1  계획", "규칙 또는 모델,"), ("2  키", "표현이 아닌"), ("3  조회", "정확 키를"), ("4  후보", "유사 후보 →"),
                   ("5  한 번 계산", "합류·소유권,"), ("6  조립", "합계·순위·")],
            steps2=["검증 후 사용", "의미로 생성", "한 번에 조회", "조건 재검증", "중복 없음", "근거"],
            guards=["테넌트·그룹·네임스페이스별 범위", "모든 키에 원본 버전 포함", "원자적 조건부 저장", "한도 · 출력 역압"],
            engines="엔진 (선택)", eng=[("임베딩 서비스", "의미 기반 후보 검색"), ("모델 엔진", "접두부 재사용, 실측 검증")],
            stores="결과 저장소", st=[("프로세스 내장", "데모 · 단일 서버"), ("저장 서버", "영속 · 여러 서버 공유"), ("저장 서버 클러스터", "16384 슬롯 라우팅")],
            ops="운영", opsl=["doctor · stats · slowlog", "무효화: 미리보기 → 적용", "감사 기록 · 지표"]),
    }[lang]
    s = SVG(1000, 700, t["title"])
    header(s, t["title"], t["sub"])
    # clients
    cw, cx0, cy = 280, 60, 108
    for i, c in enumerate(t["clients"]):
        x = cx0 + i * (cw + 20)
        s.rect(x, cy, cw, 40, C["slate_soft"], C["line"], r=20)
        s.text(x + cw / 2, cy + 25, c, 13.5, 600, C["ink"], "middle")
        s.line(x + cw / 2, cy + 42, x + cw / 2, cy + 70)
    # listeners
    ly = 176
    for i, (name, sub) in enumerate(t["listeners"]):
        x = cx0 + i * (cw + 20)
        chip(s, x, ly, cw, 52, name, sub, "slate")
    s.line(cx0 + cw / 2, ly + 54, cx0 + cw / 2, 262)
    s.line(cx0 + cw + 20 + cw / 2, ly + 54, cx0 + cw + 20 + cw / 2, 262)
    # executor
    ex, ey, ew, eh = 36, 266, 700, 228
    s.rect(ex, ey, ew, eh, C["indigo_soft"], C["indigo_line"], r=16)
    s.text(ex + 20, ey + 30, t["exec_title"], 15, 700, C["indigo"])
    sw, sx0, sy = 104, ex + 18, ey + 48
    for i, ((a, b), c2) in enumerate(zip(t["steps"], t["steps2"])):
        x = sx0 + i * (sw + 7)
        s.rect(x, sy, sw, 78, C["bg"], C["indigo_line"], r=10)
        s.text(x + sw / 2, sy + 26, a, 13, 700, C["indigo"], "middle")
        s.text(x + sw / 2, sy + 48, b, 11, 400, C["muted"], "middle")
        s.text(x + sw / 2, sy + 63, c2, 11, 400, C["muted"], "middle")
    gy = sy + 94
    gw = (ew - 36 - 10) / 2
    for i, g in enumerate(t["guards"]):
        x = ex + 18 + (i % 2) * (gw + 10)
        y = gy + (i // 2) * 40
        s.rect(x, y, gw, 32, C["bg"], C["indigo_line"], r=16, dash="3 3")
        s.text(x + gw / 2, y + 21, g, 12, 500, C["indigo"], "middle")
    # engines
    rx, rw = 760, 204
    s.rect(rx, ey, rw, eh, C["amber_soft"], C["amber_line"], r=16)
    s.text(rx + 18, ey + 30, t["engines"], 15, 700, C["amber"])
    for i, (a, b) in enumerate(t["eng"]):
        chip(s, rx + 16, ey + 48 + i * 86, rw - 32, 70, a, b, "amber")
    s.line(ex + ew + 2, ey + 110, rx - 4, ey + 110, C["amber"], color_id="amber")
    # stores
    sy2 = 540
    s.text(36, sy2 - 12, t["stores"], 15, 700, C["teal"])
    stw = (ew - 2 * 14) / 3
    for i, (a, b) in enumerate(t["st"]):
        chip(s, 36 + i * (stw + 14), sy2, stw, 64, a, b, "teal")
    s.line(ex + ew / 2, ey + eh + 2, ex + ew / 2, sy2 - 26, C["teal"], color_id="teal")
    # operations
    s.text(rx, sy2 - 12, t["ops"], 15, 700, C["ink"])
    s.rect(rx, sy2, rw, 116, C["panel"], C["line"], r=12)
    for i, o in enumerate(t["opsl"]):
        s.text(rx + 16, sy2 + 30 + i * 30, "• " + o, 12, 500, C["ink"])
    s.path(f"M{cx0 + 2 * (cw + 20) + cw / 2},{ly + 54} L{cx0 + 2 * (cw + 20) + cw / 2},{ly + 66} L{966},{ly + 66} L{966},{sy2 - 4}",
           C["faint"], dash="4 4", color_id="ink")
    s.text(36, 676, {"en": "Totals are assembled per question; only validated parts are stored, keyed by what they mean and by the source revisions they read.",
                     "ko": "합계는 질문마다 조립하고, 검증된 조각만 저장합니다. 키는 의미와 읽은 원본 버전으로 만듭니다."}[lang], 12.5, 400, C["muted"])
    return s


# ---------------------------------------------------------- 3. invalidation ---

def invalidation(lang):
    t = {
        "en": dict(
            title="A change invalidates only what read it",
            sub="The Alpha price row changes from 100 to 120. Results that never read that row stay valid.",
            src=["Alpha price  v1 → v2", "Beta price  v1", "Gamma price  v1"],
            mid=["Alpha · 100 h", "Beta · 100 h", "Gamma · 100 h"],
            ans=[("A  total", "30,000 → 32,000"), ("B  difference", "20,000 → 18,000"), ("C  total", "50,000 · unchanged")],
            cols=["Source rows", "Stored parts", "Answers"],
            legend=["recomputed", "still valid, reused"],
            foot="Every key carries the revision of each row it read, so an old result can never be found once its row has moved on."),
        "ko": dict(
            title="바뀐 것을 읽은 결과만 다시 계산합니다",
            sub="Alpha 단가가 100원에서 120원으로 바뀌면, 그 행을 읽지 않은 결과는 그대로 유효합니다.",
            src=["Alpha 단가  v1 → v2", "Beta 단가  v1", "Gamma 단가  v1"],
            mid=["Alpha · 100시간", "Beta · 100시간", "Gamma · 100시간"],
            ans=[("A  합계", "30,000 → 32,000원"), ("B  차액", "20,000 → 18,000원"), ("C  합계", "50,000원 · 변경 없음")],
            cols=["원본 행", "저장된 조각", "답변"],
            legend=["다시 계산", "유효 · 재사용"],
            foot="키마다 읽은 행의 버전이 들어 있어, 행이 바뀐 뒤에는 예전 결과를 찾을 수 없습니다."),
    }[lang]
    s = SVG(1000, 470, t["title"])
    header(s, t["title"], t["sub"])
    xs, ws = [48, 398, 720], [250, 210, 236]
    for i, c in enumerate(t["cols"]):
        s.text(xs[i], 118, c, 12, 600, C["muted"])
    ys = [134, 222, 310]
    tone = lambda bad: "rose" if bad else "teal"
    for i in range(3):
        chip(s, xs[0], ys[i], ws[0], 56, t["src"][i], "", "rose" if i == 0 else "slate")
        chip(s, xs[1], ys[i], ws[1], 56, t["mid"][i], "", tone(i == 0))
        a, b = t["ans"][i]
        chip(s, xs[2], ys[i], ws[2], 56, a, b, tone(i in (0, 1)))
        col, cid = (C["rose"], "rose") if i == 0 else (C["teal"], "teal")
        s.line(xs[0] + ws[0] + 2, ys[i] + 28, xs[1] - 4, ys[i] + 28, col, color_id=cid)
    # parts -> answers: A = Alpha + Beta, B = Alpha + Gamma, C = Beta + Gamma
    edges = [(0, 0), (1, 0), (0, 1), (2, 1), (1, 2), (2, 2)]
    for p, a in edges:
        col, cid = (C["rose"], "rose") if p == 0 else (C["teal"], "teal")
        y1, y2 = ys[p] + 28 + (p - 1) * 6, ys[a] + 28 + (p - 1) * 6
        mx = (xs[1] + ws[1] + xs[2]) / 2
        s.path(f"M{xs[1] + ws[1] + 2},{y1} C{mx},{y1} {mx},{y2} {xs[2] - 4},{y2}", col, sw=1.5, color_id=cid)
    ly = 406
    s.rect(48, ly - 12, 16, 16, C["rose_soft"], C["rose"], r=4)
    s.text(72, ly + 1, t["legend"][0], 12.5, 500, C["muted"])
    s.rect(190 if lang == "en" else 150, ly - 12, 16, 16, C["teal_soft"], C["teal"], r=4)
    s.text(214 if lang == "en" else 174, ly + 1, t["legend"][1], 12.5, 500, C["muted"])
    s.text(48, ly + 36, t["foot"], 12.5, 400, C["muted"])
    return s


# ------------------------------------------------------------ 4. deployment ---

def deployment(lang):
    t = {
        "en": dict(
            title="From a laptop to a cluster",
            sub="The same two binaries everywhere. Pick the shape that fits; the configuration says which.",
            cards=[("Try it", "one binary, no dependencies", ["splicecache-server --mode demo", "in-process store", "built-in rules and sample prices"], ["Linux · macOS · Windows", "nothing to install"]),
                   ("One host", "Compose or a system service", ["splicecache-server init", "server + store server", "optional model engine (GPU)"], ["init → check → up", "results survive restarts"]),
                   ("Kubernetes", "Helm chart or Kustomize", ["replicas behind one Service", "store server or store cluster", "autoscaling · disruption budget"], ["limits shared by all pods", "network policy · probes"])]),
        "ko": dict(
            title="노트북에서 클러스터까지",
            sub="어디서나 같은 실행 파일 두 개를 씁니다. 형태는 설정 파일 하나로 고릅니다.",
            cards=[("바로 체험", "실행 파일 하나, 의존성 없음", ["splicecache-server --mode demo", "프로세스 내장 저장소", "내장 규칙과 예시 단가"], ["Linux · macOS · Windows", "설치할 것 없음"]),
                   ("서버 한 대", "Compose 또는 시스템 서비스", ["splicecache-server init", "서버 + 저장 서버", "모델 엔진 선택 (GPU)"], ["init → check → up", "재시작해도 결과 유지"]),
                   ("Kubernetes", "Helm 차트 또는 Kustomize", ["Service 뒤 여러 복제본", "저장 서버 또는 클러스터", "자동 확장 · 중단 예산"], ["모든 파드가 한도 공유", "네트워크 정책 · 상태 검사"])]),
    }[lang]
    s = SVG(1000, 430, t["title"])
    header(s, t["title"], t["sub"])
    tones = [("indigo", C["indigo"], C["indigo_soft"], C["indigo_line"]), ("teal", C["teal"], C["teal_soft"], C["teal_line"]),
             ("amber", C["amber"], C["amber_soft"], C["amber_line"])]
    w, gap, y = 296, 20, 108
    for i, (title, sub, inner, notes) in enumerate(t["cards"]):
        x = 36 + i * (w + gap)
        _, ink, soft, line = tones[i]
        s.rect(x, y, w, 286, soft, line, r=16)
        s.text(x + 20, y + 34, title, 17, 700, ink)
        s.text(x + 20, y + 56, sub, 12.5, 400, C["muted"])
        for k, row in enumerate(inner):
            yy = y + 76 + k * 46
            s.rect(x + 20, yy, w - 40, 36, C["bg"], line, r=9)
            fam = MONO if row.startswith("splicecache") else None
            s.text(x + 34, yy + 23, row, 12 if fam else 12.5, 500, C["ink"], family=fam)
        for k, n in enumerate(notes):
            s.text(x + 20, y + 236 + k * 22, "✓ " + n, 12.5, 500, ink)
        if i < 2:
            s.line(x + w + 3, y + 143, x + w + gap - 3, y + 143, C["faint"])
    return s


os.makedirs(OUT, exist_ok=True)
for name, fn in [("reuse", reuse), ("architecture", architecture), ("invalidation", invalidation), ("deployment", deployment)]:
    for lang in ("en", "ko"):
        suffix = "" if lang == "en" else ".ko"
        with open(os.path.join(OUT, f"{name}{suffix}.svg"), "w", encoding="utf-8") as f:
            f.write(fn(lang).render())
print("written to", OUT)
