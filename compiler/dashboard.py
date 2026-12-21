"""Build a self-contained, local-only compatibility report from checked observations."""

from base64 import b64encode
from collections import Counter
from hashlib import sha256
from html import escape

from compiler import batch


SCRIPT = """
const controls = document.querySelectorAll('input,select');
const rows = Array.from(document.querySelectorAll('tbody tr'));
function filter() {
  const query = controls[0].value.trim().toLowerCase();
  let count = 0;
  for (const row of rows) {
    row.hidden = !row.textContent.toLowerCase().includes(query) ||
      Array.from(controls).slice(1).some(c => c.value && row.cells[c.dataset.column].textContent !== c.value);
    if (!row.hidden) count++;
  }
  document.querySelector('output').textContent = count.toLocaleString('ja-JP') + ' 件を表示';
}
for (const c of controls) c.addEventListener('input', filter);
filter();
"""
STYLE = """
:root{font:15px/1.6 system-ui,sans-serif;color:#182e2e;background:#f4f6f5}
main{margin:auto;max-width:1260px;padding:1rem}
header,section{background:white;border:1px solid #c8d8d2;border-radius:12px;margin-bottom:1rem}
header{padding:1rem 1.5rem;border-left:6px solid #207056}
h1{font-size:1.55rem;margin:0}
small{letter-spacing:.08em;color:#33594d}
nav{display:flex;align-items:end;gap:.8rem;flex-wrap:wrap;padding:1rem}
input,select{display:block;background:white;color:inherit;border:1px solid #829b93;border-radius:6px;font:inherit;padding:.35rem .6rem}
output{margin-left:auto;color:#155641;font-weight:650;padding:.4rem}
.table{overflow:auto;max-height:63vh}
table{border-collapse:collapse;width:100%;text-align:left;font-variant-numeric:tabular-nums}
th{position:sticky;top:0;background:#19493e;color:white}
td,th{padding:.5rem .8rem;border-bottom:1px solid #dce4e0;white-space:nowrap}
td:nth-child(2){white-space:normal;overflow-wrap:anywhere}
tr:nth-child(even){background:#f6f9f7}tr:hover{background:#ecf5ee}
td:nth-child(6){font-weight:600}tr[data-match] td:nth-child(6){color:#0d6846}
"""


def listing(records, entries, results):
    selected = {item['owner']: item for item in entries}
    for owner, r in sorted(records.items(), key=lambda pair: pair[1]['rank']):
        name = '—'
        n = 0
        detail = ''
        matched = False
        status = '比較なし'
        if r['scope']:
            name = ', '.join(r['scope']['methods'])
            n = len(r['scope']['cases'])
            matched = all(r['variants'][rt]['status'] == 'equal' for rt in batch.RUNTIMES)
            detail = f'DSL・WASM 各 {n} 件一致'
        elif owner in selected:
            name = selected[owner]['entry']
            value = results[owner]
            n = len(selected[owner]['cases'])
            labels = {
                'equal': '一致',
                'different': '差分',
                'execution-error': '実行エラー',
                'not-run': '未実行',
            }
            reasons = [value['reason']] if value['conversion'] == 'refused' else []
            if value.get('reference') == 'not-run':
                reasons.append(f'Java 未実行 {n}')
            counts = Counter()
            for rt in batch.RUNTIMES:
                trials = value['variants'][rt]
                summary = Counter(t['status'] for t in trials)
                counts.update(summary)
                reasons.append(rt.upper() + ' ' + '、'.join(f'{labels[k]} {v}' for k, v in summary.items()))
                reasons.extend(sorted({t['reason'] for t in trials if t.get('reason')}))
            detail = ' / '.join(reasons)
            matched = value['conversion'] == 'generated' and counts == {'equal': n * len(batch.RUNTIMES)}
            status = (
                '変換不可'
                if value['conversion'] == 'refused'
                else '・'.join(label for key, label in labels.items() if key != 'equal' and counts[key])
            )
        elif not r['domains']:
            status = '登録なし'
        elif r['rights']['decision'] == 'rights-hold':
            status = '権利保留'
        if matched:
            status = '選定機能一致'
        yield [
            r['rank'],
            owner,
            r['level'],
            'Hoster' if r['kind'] == 'HostPlugin' else 'Crawler',
            name,
            status,
            n,
            detail,
            len(r['api_surface']),
            len(set(r['parent_calls']) - set(r['api_surface'])),
        ]


def render(records, entries=(), results=None):
    items = list(listing(records, entries, results or {}))
    headings = [
        '順位',
        '候補',
        '分類',
        '種別',
        '対象メソッド',
        '状態',
        '予定入力数',
        '内訳・理由',
        '直接 API',
        '親のみ',
    ]
    options = []
    for i in (2, 3, 5):
        names = sorted({row[i] for row in items})
        values = ''.join(f'<option>{escape(n)}</option>' for n in names)
        options.append(
            f'<label>{headings[i]}<select data-column="{i}"><option value="">すべて</option>{values}</select></label>'
        )
    headings = ''.join('<th scope="col">' + h + '</th>' for h in headings)
    rows = []
    matched = 0
    for row in items:
        good = row[5] == '選定機能一致'
        matched += good
        cells = ''.join(f'<td>{escape(str(v))}</td>' for v in row)
        rows.append(('<tr data-match>' if good else '<tr>') + cells + '</tr>')
    script_hash = b64encode(sha256(SCRIPT.encode()).digest()).decode()
    return f"""<!doctype html>
<html lang="ja"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'sha256-{script_hash}'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<title>JD-2J　機能互換性</title><style>{STYLE}</style>
<main><header><small>JD-2J　/　r54386　/　所有者専用</small>
<h1>選定機能が一致した候補　{matched:,} / {len(items):,}</h1>
<p>Java と DSL・WASM の両方で、指定した入力の結果が一致した件数です。
全クラスの互換性と Java の必要性は未測定です。上流由来の全候補の再配布を保留しています。</p></header>
<section><nav aria-label="絞り込み"><label>検索<input placeholder="クラス・メソッド・理由" type="search" autocomplete="off"></label>
{''.join(options)}<output aria-live="polite"></output></nav>
<div class="table" tabindex="0" role="region" aria-label="候補ごとの検証状況"><table>
<thead><tr>{headings}</tr></thead><tbody>{''.join(rows)}</tbody></table></div></section>
<p>API の欄は静的な呼出し先の署名数です。「親のみ」はプラグイン固有の親クラスのうち、子と重ならない署名を数えます。実際に通った経路は差分試験で判定します。</p>
</main><script>{SCRIPT}</script></html>
"""
