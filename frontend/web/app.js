(() => {
  "use strict";
  const byId = id => document.getElementById(id);
  const pages = {queue:"ダウンロードキュー",done:"完了と中止",plugins:"プラグイン",settings:"設定",history:"操作ログ"};
  const roles = {admin:"管理者",operator:"操作",reader:"閲覧"};
  const states = {
    queued:"待機中", running:"ダウンロード中", pausing:"一時停止中", paused:"一時停止",
    publishing:"保存中", complete:"完了", failed:"失敗", cancelling:"中止処理中", cancelled:"中止済み"
  };
  const errors = {400:"入力内容を確認してください。",401:"接続が失効しました。再接続してください。",403:"この操作は許可されていません。",
    404:"対象がありません。",409:"同名のファイル、または最新の転送状態を確認してください。",429:"リクエストが多すぎます。少し待ってください。",
    collision:"同じ保存名のファイルか転送があります。別の保存名を指定してください。"};
  const causes = {
    __proto__:null,
    transfer:() => "配信元・空き容量・ハッシュを確認してください。",
    collision:() => "保存先に同じ名前のファイルがあります。中止し、別の保存名で登録し直してください。",
    integrity:() => "サイズか SHA-256 が指定値と違うか、転送中のファイルが保存先で変更されました。指定値、配信元、保存先を確認し、中止して登録し直してください。",
    unavailable:job => "配信元が応答しないか、エラーを返しました。再試行 " + job.retries + " 回で打ち切りました。時間をおいて再開してください。"
  };
  // The daemon sends a bounded window. "past" holds one page of older finished jobs while someone reads them.
  let token = "", approval = "", role = "", page = "queue", snapshot, past, timer;
  const activeRows = 500, finishedRows = 50;
  const finished = job => job.state==="complete" || job.state==="cancelled";
  const pause = ms => new Promise(resolve => setTimeout(resolve,ms));
  const elem = (tag,text) => {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    return node;
  };

  function announce(text, failed=false) {
    clearTimeout(timer);
    byId("error").textContent = failed ? text : "";
    byId("notice").textContent = failed ? "" : text;
    timer = setTimeout(() => {
      byId("notice").textContent = "";
      byId("error").textContent = "";
    }, failed ? 9000 : 5200);
  }

  async function request(path, body, streaming=false) {
    const active = token;
    const headers = {};
    if (token) headers.Authorization = "Bearer " + token;
    if (body) Object.assign(headers, {"Content-Type":"application/json","X-JD2J":"1"});
    const res = await fetch("/v1/" + path, {
      headers, method:body ? "POST" : "GET", body:body ? JSON.stringify(body) : undefined,
      signal:streaming ? undefined : AbortSignal.timeout(15000),
      redirect:"error",credentials:"omit",cache:"no-store",mode:"same-origin",keepalive:path==="leave"
    });
    if (active !== token) throw "ended";
    if (!res.ok) {
      const reason = res.status===409 && (await res.json().catch(() => null))?.reason;
      if (active !== token) throw "ended";
      throw reason==="collision" ? reason : res.status;
    }
    const data = streaming ? res : await res.json();
    if (active !== token) throw "ended";
    return data;
  }

  function lock(button) {
    if (button.hasAttribute("aria-busy") || button.hasAttribute("data-waiting")) button.setAttribute("aria-disabled","true");
    else button.removeAttribute("aria-disabled");
  }

  function perform(button, fn) {
    if (button.getAttribute("aria-disabled")==="true") return;
    button.setAttribute("aria-busy","true");
    lock(button);
    Promise.resolve().then(fn).catch(e => {
      if (e === "ended") return;
      if (e === 401) disconnect();
      announce(errors[e] || "操作に失敗しました。デーモンの状態を確認してください。", true);
    }).finally(() => {
      button.removeAttribute("aria-busy");
      lock(button);
    });
  }

  function disconnect() {
    resetProposal();
    composer(false);
    token = "";
    approval = "";
    byId("revoke").textContent = "";
    byId("revoke").hidden = true;
    role = "";
    snapshot = past = undefined;
    document.querySelector(".skip").hidden = true;
    byId("workspace").hidden = true;
    for (const id of ["identity","count","finished","totals"]) byId(id).textContent = "";
    byId("connection").textContent = "接続中";
    byId("defaults").reset();
    announce("");
    byId("pairing").hidden = false;
    byId("connect").hidden = false;
    byId("challenge").hidden = true;
    byId("grant").textContent = "";
    byId("composer").reset();
    byId("account").reset();
    byId("site").reset();
    byId("composer").elements.plugin.replaceChildren();
    byId("composer").elements.site.replaceChildren();
    for (const id of ["log","accounts","jobs","plugin-list","sites"]) byId(id).replaceChildren();
    byId("connect").focus();
  }

  async function leave() {
    try {
      await request("leave",{});
    } catch (e) {
      if (e!==401) {
        if (role && e!=="ended") {
          const help = byId("revoke");
          help.textContent = "解除を再試行するか、デーモンの端末で実行してください　revoke " + approval;
          help.hidden = false;
          help.scrollIntoView({block:"nearest"});
        }
        throw e;
      }
    }
    disconnect();
  }
  byId("withdraw").onclick = byId("leave").onclick = e => perform(e.currentTarget,leave);
  window.addEventListener("pagehide",() => {
    if (token) request("leave",{}).catch(() => {});
    disconnect();
  });
  byId("address").textContent = location.origin;
  byId("connect").onclick = event => perform(event.currentTarget,async () => {
    const pair = await request("pair",{});
    if (!/^[A-Z2-7]{10}$/.test(pair.code) || !/^[A-Z2-7]{26}$/.test(pair.token)) throw 400;
    token = pair.token;
    approval = pair.code;
    let failures = 0;
    byId("pair-help").textContent = "デーモンの端末に次のコマンドを入力してください。";
    byId("pair-roles").hidden = false;
    byId("withdraw").textContent = "接続申請を取り消す";
    byId("pair-status").textContent = "承認待ち";
    byId("connect").hidden = true;
    byId("grant").textContent = "grant " + pair.code + " operator";
    byId("challenge").hidden = false;
    byId("grant").focus();
    try {
      while (token === pair.token) {
        let status;
        try {
          status = await request("session");
          failures = 0;
          byId("pair-status").textContent = "承認待ち";
        } catch (e) {
          if (e===401 || e==="ended" || ++failures>=3) throw e;
          byId("pair-status").textContent = "承認結果を再確認中";
          await pause(1000);
          continue;
        }
        if (!status.role) {
          await pause(500);
          continue;
        }
        if (token !== pair.token) return;
        role = status.role;
        byId("identity").textContent = roles[role] + (roles[status.actor] ? "" : " · " + status.actor);
        for (const key of ["settings","history"]) {
          document.querySelector('[data-page="' + key + '"]').hidden = role !== "admin";
        }
        byId("pairing").hidden = true;
        byId("workspace").hidden = false;
        document.querySelector(".skip").hidden = false;
        byId("grant").textContent = "";
        await show("queue");
        follow(pair.token);
        return;
      }
    } catch (e) {
      if (token !== pair.token) return;
      if (e===401) disconnect();
      else {
        try {
          await leave();
        } catch {
          if (token !== pair.token) return;
          byId("pair-help").textContent = "解除を再試行するか、デーモンの端末で次のコマンドを実行してください。";
          byId("pair-roles").hidden = true;
          byId("grant").textContent = "revoke " + pair.code;
          byId("pair-status").textContent = "接続の解除を確認できません";
          byId("withdraw").textContent = "解除を再試行";
          byId("grant").focus();
          return;
        }
      }
      throw e;
    }
  });

  // A daemon without /v1/queue/events sends every job. Keep the rows it would have sent, and count the rest.
  function windowed(data) {
    const active = data.jobs.filter(j=>!finished(j));
    const total = state => data.jobs.filter(j=>j.state===state).length;
    return {...data,older:"",outdated:true,jobs:[...active.slice(0,activeRows),...data.jobs.filter(finished).slice(-finishedRows).reverse()],
      counts:{active:active.length,running:total("running"),failed:total("failed"),complete:total("complete"),cancelled:total("cancelled")}};
  }

  async function follow(active) {
    let failures = 0, path = "queue/events";
    while (token === active) {
      try {
        const response = await request(path,null,true);
        const reader = response.body.getReader();
        const decoder = new TextDecoder();
        let pending = "";
        while (token === active) {
          const {value,done} = await reader.read();
          if (done || token !== active) break;
          pending += decoder.decode(value,{stream:true});
          let end;
          while ((end = pending.indexOf("\n\n")) >= 0) {
            const event = pending.slice(0,end);
            pending = pending.slice(end+2);
            if (event.startsWith("data: ")) {
              const data = JSON.parse(event.slice(6));
              update(data.counts ? data : windowed(data));
              byId("connection").textContent = "接続中";
              failures = 0;
            }
          }
        }
        await reader.cancel();
      } catch (e) {
        if (e === 404 && token === active && path !== "events") {
          path = "events";
          continue;
        }
        if (e === 401 && token === active) {
          disconnect();
          announce(errors[401],true);
          return;
        }
      }
      if (token !== active) return;
      byId("connection").textContent = "再接続中";
      if (++failures === 4) announce("再接続中です。デーモンを確認してください。",true);
      await pause(failures >= 4 ? 5000 : 1200);
    }
  }

  function update(data) {
    if (snapshot && data.settings.notify) {
      const old = new Map(snapshot.jobs.map(j => [j.id,j.state]));
      const done = data.jobs.filter(j => old.get(j.id) !== j.state && ["complete","failed"].includes(j.state));
      if (done.length) announce(done.map(j => j.name + " · " + states[j.state]).join("、"));
    }
    const changed = ["plugins","origins"].some(key=>JSON.stringify(snapshot?.[key])!==JSON.stringify(data[key]));
    const accountsChanged = JSON.stringify(snapshot?.sites)!==JSON.stringify(data.sites);
    const previous = snapshot;
    snapshot = data;
    byId("count").textContent = data.counts.active;
    byId("finished").textContent = data.counts.complete + data.counts.cancelled;
    if (changed) plugins(previous);
    if (accountsChanged || changed) sites();
    if (page === "queue" || page === "done") render();
    if (reportConnection && page === "queue" && byId("main").getClientRects().length &&
        data.jobs.filter(j=>!finished(j)).length === byId("jobs").childElementCount) {
      reportConnection = false;
      fetch("/connected",{method:"POST", credentials:"omit", redirect:"error", mode:"same-origin",
        headers:{"Content-Type":"application/json","X-JD2J":"1"}, body:"{}"}).catch(()=>{});
    }
  }

  let attempt = 0, proposal = "";
  function composer(open) {
    attempt++;
    byId("composer").hidden = !open;
    byId("add").setAttribute("aria-expanded",String(open));
    if (open) {
      const fields=byId("composer").elements;
      fields.plugin.replaceChildren(new Option("直接ダウンロード",""));
      for (const [id,enabled] of Object.entries(snapshot?.plugins || {})) {
        const origin=snapshot.origins[id];
        if (enabled && origin!=="https://files.example") fields.plugin.add(new Option(id+" · "+origin,id));
      }
      for (const [id,origin] of Object.entries(snapshot?.crawlers || {})) {
        fields.plugin.add(new Option("署名付き · "+id+" · "+origin,id));
      }
      siteOptions();
      fields.url.focus();
    } else byId("composer").reset();
  }

  function siteOptions() {
    const fields=byId("composer").elements;
    fields.site.replaceChildren(new Option("使用しない",""));
    for (const [name,plugin] of Object.entries(snapshot?.sites || {})) {
      if (fields.plugin.value===plugin) fields.site.add(new Option(name,name));
    }
    byId("use-site").hidden=fields.site.options.length===1;
  }
  byId("composer").elements.plugin.onchange=siteOptions;

  async function show(next) {
    page = next;
    past = undefined;
    const transfers = page === "queue" || page === "done";
    for (const button of document.querySelectorAll("nav button")) {
      if (button.dataset.page === page) button.setAttribute("aria-current","page");
      else button.removeAttribute("aria-current");
    }
    byId("title").textContent = pages[page];
    byId("main").focus({preventScroll:true});
    window.scrollTo(0,0);
    byId("add").hidden = role === "reader" || page !== "queue";
    composer(false);
    byId("transfers").hidden = !transfers;
    for (const name of ["plugins","history","settings"]) byId(name).hidden = name !== page;
    if (transfers) render();
    if (page === "settings") {
      const {settings} = await request("settings");
      const fields = byId("defaults").elements;
      fields.parts.value = settings.parts;
      fields.priority.value = settings.priority;
      fields.notify.checked = settings.notify;
    }
    if (page === "settings" || page === "history") await admin();
  }

  for (const button of document.querySelectorAll("nav button")) {
    button.onclick = () => perform(button,() => show(button.dataset.page));
  }
  const add = byId("add");
  add.onclick = () => {
    if (!add.hasAttribute("aria-busy")) composer(byId("composer").hidden);
  };
  byId("dismiss").onclick = () => { composer(false);byId("add").focus(); };

  function submit(id, fn) {
    const form = byId(id);
    form.onsubmit = e => {
      e.preventDefault();
      perform(form.querySelector(".primary"),() => fn(form.elements));
    };
  }

  function resetProposal() {
    proposal = "";
    byId("proposal").close();
    byId("plan-details").replaceChildren();
  }

  function decide(approve) {
    const id = proposal;
    if (!id) return;
    perform(add,async () => {
      resetProposal();
      add.focus();
      await request("confirm",{id,approve});
      announce(approve ? "キューに追加しました。" : "ダウンロードを見送りました。");
    });
  }
  byId("discard").onclick = () => decide(false);
  byId("confirm").onclick = () => decide(true);
  byId("proposal").oncancel = e => { e.preventDefault(); decide(false); };

  byId("composer").oninput = () => { attempt++; };
  submit("composer",async fields => {
    if (add.hasAttribute("aria-busy") || byId("composer").hidden) return;
    const current = ++attempt;
    const input = {url:fields.url.value,sha256:fields.sha256.value,plugin:fields.plugin.value,site:fields.site.value};
    if (fields.name.value) input.name=fields.name.value;
    if (fields.size.value) input.size=fields.size.valueAsNumber;
    const p = await request("plan",input);
    if (attempt !== current) {
      await request("confirm",{id:p.id,approve:false});
      return;
    }
    composer(false);
    proposal=p.id;
    const rows = [
      ["保存名",p.name],["取得先",p.origin],["処理",p.plugin || "直接ダウンロード"],
      ["参照名",p.site || "なし"],["サイズ",p.size===undefined ? "不明" : p.size.toLocaleString("ja-JP")+" バイト"],
      ["SHA-256",p.sha256 || "指定なし"],["分割数",p.parts],["優先度",p.priority],
      ["承認期限",new Date(p.expires_ms).toLocaleTimeString("ja-JP")]
    ];
    if (p.sequence) rows.splice(3,0,["配布連番",p.sequence],["転送条件","GET・1接続・再開時は先頭から"]);
    byId("plan-details").replaceChildren(...rows.flatMap(([key,value]) => [elem("dt",key),elem("dd",value)]));
    byId("proposal").showModal();
    byId("discard").focus();
  });

  function units(value) {
    if (value < 1024) return value + " B";
    if (value < 1048576) return (value/1024).toFixed(1) + " KiB";
    return (value/1048576).toFixed(1) + " MiB";
  }

  function render() {
    const completed = page === "done";
    const counts = snapshot?.counts || {active:0,running:0,complete:0,cancelled:0};
    const shown = (past || snapshot)?.jobs.filter(job => finished(job) === completed) || [];
    const list = byId("jobs");
    const rows = new Map([...list.children].map(li => [li.dataset.id,li]));
    const total = completed ? counts.complete + counts.cancelled : counts.active;
    let text = completed ? "完了 " + counts.complete : "未完了 " + total;
    if (completed && counts.cancelled) text += "・中止 " + counts.cancelled;
    text += " 件";
    if (past) text += "のうち以前の " + shown.length + " 件";
    else if (shown.length < total) text += "のうち" + (completed ? "新しい " : " ") + shown.length + " 件";
    if (!completed) text += "　 /　 転送中 " + counts.running + " 件";
    if (completed && snapshot?.outdated && shown.length < total) text += "　デーモンを更新すると、以前の履歴も表示できます。";
    byId("totals").textContent = text;
    byId("pages").hidden = !completed || !past && !snapshot?.older;
    byId("older").toggleAttribute("data-waiting",!(past || snapshot)?.older);
    byId("newest").toggleAttribute("data-waiting",!past);
    lock(byId("older"));
    lock(byId("newest"));
    byId("empty").hidden = shown.length > 0;
    byId("empty-title").textContent = completed ? "完了または中止した転送はありません" : "キューは空です";
    byId("empty-text").textContent = completed ? "ダウンロードが終わると、ここに表示されます。" :
      (role==="reader" ? "追加された転送の進捗をここで確認できます。" : "リンクを追加すると、ここで進捗を確認できます。");
    const kept = new Set(shown.map(job => job.id));
    for (const [id,li] of rows) {
      if (kept.has(id)) continue;
      if (li.contains(document.activeElement)) byId("main").focus();
      li.remove();
    }
    for (const [index,job] of shown.entries()) {
      let li = rows.get(job.id);
      if (!li) {
        li = byId("job").content.firstElementChild.cloneNode(true);
        li.dataset.id = job.id;
        li.querySelector("strong").textContent = job.name;
        li.querySelector("progress").setAttribute("aria-label",job.name + " の進捗");
      }
      // Moving a row drops its focus, so leave the ones already in place.
      if (list.children[index] !== li) list.insertBefore(li,list.children[index] || null);
      li.dataset.state = job.state;
      const progress = li.querySelector("progress");
      let size = units(job.received);
      if (job.total >= 0) size += " / " + units(job.total);
      const pct = job.state==="complete" ? 100 : (job.total > 0 ? Math.floor(100*job.received/job.total) : null);
      if (pct === null) progress.removeAttribute("value");
      else progress.value = pct;
      progress.hidden = pct === null && job.state !== "running";
      li.querySelector("small").textContent = (states[job.state] || job.state) + " · " + size +
        (pct === null ? "" : " · " + pct + "%");
      const expired = job.error==="expired";
      if (expired) li.querySelector("small").textContent += " · 計画の期限切れ。中止してリンクを再登録してください。";
      else if (job.state==="failed") li.querySelector("small").textContent += " · " + (causes[job.error] || causes.transfer)(job);
      const running = ["queued","running"].includes(job.state);
      const paused = ["paused","failed"].includes(job.state);
      const change = li.querySelector(".change");
      const cancel = li.querySelector(".cancel");
      const waiting = job.state === "pausing";
      const hide = role === "reader" || !(running || paused || waiting);
      if (hide && li.contains(document.activeElement)) byId("main").focus({preventScroll:true});
      li.querySelector(".controls").hidden = hide;
      change.toggleAttribute("data-waiting",waiting || expired);
      lock(change);
      change.textContent = expired ? "期限切れ" : waiting ? states.pausing : running ? "一時停止" : "再開";
      for (const button of [change,cancel]) {
        button.setAttribute("aria-label",button.textContent + " " + job.name);
        button.onclick = () => {
          if (button === cancel && !window.confirm("このダウンロードを中止して、一時ファイルを破棄しますか？")) return;
          const action = button === cancel ? "cancel" : (running ? "pause" : "resume");
          perform(button,() => request("control",{id:job.id,action}));
        };
      }
    }
  }
  byId("older").onclick = event => perform(event.currentTarget,async () => {
    const from = (past || snapshot)?.older;
    if (!from) return;
    const older = await request("queue/older/" + from);
    if (page !== "done") return;
    past = older;
    render();
    window.scrollTo(0,0);
  });
  byId("newest").onclick = () => {
    past = undefined;
    render();
  };

  function plugins(previous) {
    const list = byId("plugin-list");
    const focused = document.activeElement.closest("[data-plugin]")?.dataset.plugin;
    const wasRun = document.activeElement.classList.contains("primary");
    const old = new Map([...list.children].map(card=>[card.dataset.plugin,card]));
    for (const [id,enabled] of Object.entries(snapshot.plugins)) {
      const current = old.get(id);
      if (current && previous?.plugins[id]===enabled && previous.origins[id]===snapshot.origins[id]) continue;
      const card = elem("div");
      card.className = "card plugin";
      card.dataset.plugin = id;
      const heading = elem("div");
      heading.append(elem("strong",id),elem("br"),elem("small",enabled ? "有効" : "無効"));
      if (role!=="admin") heading.append(elem("p",snapshot.origins[id]));
      const actions = elem("div");
      actions.className = "actions";
      if (role === "admin") {
        const label = elem("label","配信元（スキームとホスト、必要ならポート）");
        const origin = elem("input");
        origin.value = snapshot.origins[id];
        origin.type = "url";
        origin.disabled = enabled;
        origin.autocomplete = "off";
        origin.spellcheck = false;
        label.append(origin);
        heading.append(label);
        const toggle = elem("button",enabled ? "無効にする" : "有効にする");
        toggle.setAttribute("aria-label",id + " を" + toggle.textContent);
        toggle.onclick = () => perform(toggle,async () => {
          await request("plugins",{id,enabled:!enabled,origin:origin.value});
          announce("プラグインの設定を保存しました。");
        });
        actions.append(toggle);
      }
      if (role !== "reader" && enabled) {
        const run = elem("button","試す");
        run.className = "primary";
        run.setAttribute("aria-label",id + " を試す");
        run.onclick = () => perform(run,async () => {
          const result = await request("preview",{id});
          announce(result.name + " · リンク " + result.links + " 件");
        });
        actions.append(run);
      }
      card.append(heading,actions);
      if (current) current.replaceWith(card);
      else list.append(card);
      if (id===focused) {
        const target = wasRun && actions.querySelector(".primary") || actions.querySelector("button");
        (target || byId("main")).focus();
      }
    }
  }

  function sites() {
    if (byId("sites").contains(document.activeElement)) byId("site").elements.alias.focus();
    byId("sites").replaceChildren();
    if (role!=="admin") return;
    for (const [name,plugin] of Object.entries(snapshot.sites)) {
      const li=elem("li",name+" · "+snapshot.origins[plugin]);
      const remove=elem("button","削除");
      remove.setAttribute("aria-label",name+" の参照を削除");
      remove.onclick=()=>perform(remove,async ()=>{
        if (!window.confirm("参照を削除すると関連する転送は次の通信時に停止します。続けますか？")) return;
        await request("sites",{name,plugin:"remove"});
        announce("取得先の参照を削除しました。");
      });
      li.append(remove);
      byId("sites").append(li);
    }
  }
  submit("site",async f=>{
    await request("sites",{name:f.alias.value,plugin:"example-hoster"});
    byId("site").reset();
    announce("取得先の参照を登録しました。");
  });

  submit("defaults",async f => {
    await request("settings",{parts:Number(f.parts.value),priority:Number(f.priority.value),notify:f.notify.checked});
    announce("新しい転送に設定を適用します。");
  });
  submit("account",async f => {
    await request("accounts",{name:f.account.value,role:f.role.value});
    byId("account").reset();
    await admin();
    announce("操作アカウントを保存しました。");
  });

  async function admin() {
    const data = await request("admin");
    if (byId("accounts").contains(document.activeElement)) byId("account").elements.account.focus();
    byId("accounts").replaceChildren();
    for (const [name,access] of Object.entries(data.accounts)) {
      const li = elem("li",name + " · " + roles[access]);
      const remove = elem("button","削除");
      remove.setAttribute("aria-label",name + " を削除");
      remove.onclick = () => {
        if (!window.confirm("このアカウントを削除し、接続を終了しますか？")) return;
        perform(remove,async () => {
          await request("accounts",{name,role:"remove"});
          await admin();
          announce("操作アカウントを削除しました。");
        });
      };
      li.append(remove);
      byId("accounts").append(li);
    }
    const actions = {grant:"接続承認",revoke:"接続解除",rejected:"承認拒否",admin:"管理画面",jobs:"追加",
      leave:"接続終了",control:"転送操作",settings:"設定変更",accounts:"アカウント管理",sites:"取得先の参照",plugins:"プラグイン設定",preview:"動作確認",plan:"取得計画の作成",confirm:"取得計画への応答"};
    byId("log").replaceChildren(...data.log.reverse().map(item => {
      const li = elem("li");
      li.append(elem("small",new Date(item.time_ms).toLocaleString("ja-JP")),elem("span",item.actor),
        elem("span",actions[item.action] || item.action),elem("strong",String(item.status)));
      return li;
    }));
  }
  byId("refresh").onclick = event => perform(event.currentTarget,admin);

  // Only a desktop launched with -connect serves this page. Reloading it must not request another session.
  let reportConnection = location.pathname === "/connect";
  if (reportConnection) {
    history.replaceState(null, "", "/");
    const button = byId("connect");
    if (button.getClientRects().length && !button.hidden) button.click();
  }
})();
