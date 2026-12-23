"use strict";
const find = selector => document.querySelector(selector);
const id = name => document.getElementById(name);
async function signal(event) {
  if (config.notify) return config.notify(event);
  const res = await fetch("/probe/" + event, {credentials:"omit",cache:"no-store",redirect:"error",signal:AbortSignal.timeout(8000)});
  check(res.status===204);
}
let stage = "start";
function check(value) {
  if (!value) throw new Error(stage);
}
async function until(label, condition) {
  stage = label;
  if (condition()) return;
  await new Promise((resolve,reject) => {
    const finish = ok => {
      observer.disconnect();
      clearTimeout(timer);
      if (ok) resolve();
      else reject(new Error(label));
    };
    const observer = new MutationObserver(() => {
      if (condition()) finish(true);
      else if (!["busy","leave","taken"].includes(label) && id("error").textContent) finish(false);
    });
    const timer = setTimeout(()=>finish(false),25000);
    observer.observe(document.body,{subtree:true,childList:true,attributes:true});
  });
}
function click(element) {
  check(element && !element.disabled && element.getAttribute("aria-disabled")!=="true" && element.getClientRects().length);
  element.focus();
  if (document.activeElement!==element) stage="focus-"+stage;
  check(document.activeElement===element);
  element.click();
}
async function page(name) {
  stage="page-"+name;
  click(find('[data-page="'+name+'"]'));
  await until("navigate-"+name,()=>document.activeElement===id("main") && find('[aria-current="page"]').dataset.page===name);
}
async function review(name, approve, plugin=false, outcome="decision") {
  await until("proposal",()=>id("proposal").open);
  check(document.activeElement===id("discard") && !id("composer").elements.url.value);
  const text=id("plan-details").textContent;
  check(text.includes(config.origin) && text.includes(name) && !text.includes("PRIVATE") && !text.includes("signed="));
  check(plugin ? text.includes("example-hoster") && text.includes("library") : text.includes(config.digest));
  check(id("proposal").scrollWidth<=id("proposal").clientWidth+1);
  click(id(approve ? "confirm" : "discard"));
  await until(outcome,()=>!id("proposal").open && !id("add").hasAttribute("aria-busy"));
}

async function add(path,name,approve=true,outcome="decision") {
  click(id("add"));
  const form = id("composer");
  check(document.activeElement===form.elements.url && form.elements.url.type==="password");
  form.elements.url.value=config.origin+path+"?signed=PRIVATE";
  form.elements.name.value=name;
  form.elements.sha256.value=config.digest;
  click(form.querySelector(".primary"));
  await review(name, approve, false, outcome);
}
async function browse() {
  if (id("pages").hidden) return;
  const names=()=>[...document.querySelectorAll("#jobs strong")].map(name=>name.textContent);
  const newest=names();
  click(id("older"));
  await until("older",()=>id("totals").textContent.includes("以前"));
  check(newest.length===50 && names().length===50 && !names().some(name=>newest.includes(name)));
  check(id("newest").getAttribute("aria-disabled")!=="true");
  click(id("newest"));
  await until("newest",()=>id("totals").textContent.includes("新しい"));
  check(names()[0]===newest[0]);
}
async function run() {
  check(id("address").textContent===location.origin);
  check(id("connect").offsetWidth && getComputedStyle(id("workspace")).display==="none");
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth);
  await signal("ready");
  if (["bench","wide"].includes(config.mode)) {
    await signal("size-"+document.documentElement.clientWidth+"-"+window.innerHeight);
    click(id("connect"));
    await until("challenge",()=>id("grant").textContent.length);
    await signal("pair-"+id("grant").textContent.split(" ")[1]);
    await until("login",()=>id("identity").textContent==="管理者" && id("plugin-list").children.length===2);
    if (id("finished").textContent==="0") {
      click(id("add"));
      const form=id("composer");
      form.elements.url.value=config.origin+"/file/alpha";
      form.elements.name.value="sample.bin";
      click(form.querySelector(".primary"));
      await until("review",()=>id("proposal").open);
      check(id("plan-details").textContent.includes("sample.bin"));
      click(id("confirm"));
    }
    await until("saved",()=>id("finished").textContent==="1");
    await page("done");
    check(id("jobs").children.length===1 && find("#jobs li").dataset.state==="complete");
    check(id("jobs").textContent.includes("sample.bin"));
    await signal("populated");
    // Reading only the two ends keeps this cheap while memory is sampled with a long list.
    const ends=setInterval(()=>{
      const list=id("jobs");
      if (![list.firstElementChild,list.lastElementChild].some(li=>li?.querySelector("strong").textContent==="last.bin")) return;
      clearInterval(ends);
      signal("drawn-last").then(browse).then(()=>signal("paged")).catch(()=>signal("failed-"+stage));
    },500);
    return;
  }
  // Exercise the window past the point where a hidden macOS WebView can suspend its driver.
  const desktopTick = config.mode==="desktop" && new Promise(resolve=>setTimeout(resolve,12000));
  stage="labels";
  if (config.mode==="browser") check(document.documentElement.clientWidth<=500);
  check(document.documentElement.lang==="ja" && id("notice").getAttribute("role")==="status");
  check(id("error").getAttribute("role")==="alert");
  for (const field of document.querySelectorAll("input,select")) check(field.labels.length);
  for (const b of document.querySelectorAll("button")) check(b.textContent.trim()||b.hasAttribute("aria-label"));
  stage="abandon";
  const fetchAPI = window.fetch;
  window.fetch = (url,options) => ["/v1/session","/v1/leave"].includes(url) ?
    Promise.resolve(new Response("{}",{status:503})) : fetchAPI(url,options);
  click(id("connect"));
  await until("withdraw",()=>id("grant").textContent.startsWith("revoke ") && !id("connect").hasAttribute("aria-disabled"));
  check(document.activeElement===id("grant") && id("pair-roles").hidden);
  // Name the reply in the failure, because the page shows one message for several causes. 000 means no reply.
  let reply = "";
  window.fetch = async (url,options) => {
    reply = "-000";
    const res = await fetchAPI(url,options);
    reply = "-" + res.status;
    return res;
  };
  click(id("withdraw"));
  await until("released",()=>!id("connect").hidden && !id("grant").textContent).catch(e=>{
    stage += reply;
    throw e;
  });
  let interrupted = false;
  window.fetch = async (url,options) => {
    const res = await fetchAPI(url,options);
    if (url==="/v1/session" && res.ok && !interrupted && (await res.clone().json()).role) {
      interrupted = true;
      throw new TypeError("interrupted");
    }
    return res;
  };
  stage="connect";
  click(id("connect"));
  await until("challenge",()=>id("grant").textContent.length);
  const code=id("grant").textContent.split(" ")[1];
  check(/^[A-Z2-7]{10}$/.test(code));
  await signal("pair-"+code);
  await until("login",()=>id("identity").textContent==="管理者" && id("plugin-list").children.length===2);
  check(interrupted);
  window.fetch = fetchAPI;
  await page("settings");
  const settings=id("defaults");
  await until("settings",()=>settings.elements.parts.value==="1" && !find('[data-page="settings"]').hasAttribute("aria-disabled"));
  settings.elements.priority.value="4";
  click(settings.querySelector(".primary"));
  await until("save",()=>id("notice").textContent.includes("適用"));
  const accounts=id("account");
  accounts.elements.account.value="testreader";
  click(accounts.querySelector(".primary"));
  await until("account",()=>id("accounts").textContent.includes("testreader"));
  await page("plugins");
  const plugin='[data-plugin="example-crawler"]';
  const alias='[data-plugin="example-hoster"]';
  click(find(plugin+" button"));
  const editing=find(alias+" input");
  editing.value=config.origin;
  editing.focus();
  await until("enable",()=>find(plugin+" .primary"));
  check(document.activeElement===editing && find(alias+" input").value===config.origin);
  click(find(plugin+" .primary"));
  await until("preview",()=>id("notice").textContent.includes("example.bin"));
  click(find(alias+" button"));
  await until("enable-hoster",()=>find(alias+" .primary"));
  check(document.activeElement===find(alias+" button"));
  await page("settings");
  const site=id("site");
  site.elements.alias.value="library";
  click(site.querySelector(".primary"));
  await until("site",()=>id("sites").textContent.includes("library"));
  await page("history");
  await until("audit",()=>id("log").textContent.includes("動作確認"));
  check(!document.body.textContent.includes(code));
  await signal("configured");
  await page("queue");
  let checkedBusy = false;
  window.fetch = async (url, options) => {
    const result = await fetchAPI(url, options);
    if (url === "/v1/confirm" && result.ok) {
      stage = "pending-decision";
      check(id("add").getAttribute("aria-disabled")==="true");
      id("add").click();
      check(id("composer").hidden && !id("proposal").open);
      checkedBusy = true;
    }
    return result;
  };
  await add("/pause","discard.bin",false);
  window.fetch = fetchAPI;
  check(checkedBusy);
  check(!id("jobs").children.length && id("notice").textContent.includes("見送り"));
  await add("/pause","check.bin");
  await until("add-reply",()=>id("composer").hidden);
  const row=()=>find("#jobs li");
  await until("progress",()=>row()?.dataset.state==="running" && row().querySelector("progress").value>0);
  stage="progress-label";
  const progress=row().querySelector("progress");
  check(progress.value<100 && progress.getAttribute("aria-label").includes("check.bin"));
  stage="progress-privacy";
  check(!document.body.textContent.includes("PRIVATE") && !id("composer").elements.url.value);
  stage="progress-width";
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth);
  stage="pause-control";
  click(row().querySelector(".change"));
  await until("pause",()=>row()?.dataset.state==="paused" && !row().querySelector(".change").hasAttribute("aria-disabled"));
  const resume = row().querySelector(".change");
  check(document.activeElement===resume && resume.textContent==="再開");
  await signal("paused");
  check(document.activeElement===resume);
  resume.click();
  await until("resume",()=>id("finished").textContent==="1" && id("notice").textContent.includes("check.bin"));
  check(document.activeElement===id("main"));
  await page("done");
  check(row().dataset.state==="complete" && row().querySelector("progress").value===100);
  await page("queue");
  click(id("add"));
  const mapped=id("composer").elements;
  mapped.url.value=config.origin+"/item/alpha";
  mapped.name.value="alias.bin";
  mapped.plugin.value="example-hoster";
  mapped.plugin.dispatchEvent(new Event("change"));
  mapped.site.value="library";
  check(mapped.site.value==="library" && !id("use-site").hidden);
  click(id("composer").querySelector(".primary"));
  await review("alias.bin",true,true);
  await until("alias",()=>id("composer").hidden && id("finished").textContent==="2");
  await signal("aliased");
  if (config.origin.startsWith("https://")) {
    for (const answer of ["discard","confirm"]) {
      click(id("add"));
      mapped.url.value=config.origin+"/item/alpha";
      mapped.name.value="crawler.bin";
      mapped.plugin.value="test-link.dsl";
      mapped.plugin.dispatchEvent(new Event("change"));
      check(mapped.plugin.value==="test-link.dsl" && id("use-site").hidden);
      click(id("composer").querySelector(".primary"));
      await until("crawler-plan",()=>id("proposal").open);
      const text=id("plan-details").textContent;
      check(["crawler.bin",config.origin,"test-link.dsl","配布連番1","再開時は先頭から"].every(part=>text.includes(part)));
      check(!text.includes("/item/") && !text.includes("/v1/") && id("finished").textContent==="2");
      click(id(answer));
      await until("crawler-answer",()=>!id("proposal").open && !id("add").hasAttribute("aria-busy"));
    }
    await until("crawler-complete",()=>id("finished").textContent==="3");
    for (const [path,name,words] of [["/small","mismatch.bin",["SHA-256","変更","登録し直"]],["/unavailable","retry.bin",["再試行 2 回","再開"]]]) {
      await add(path,name);
      const failed=()=>[...document.querySelectorAll('#jobs li[data-state="failed"]')].find(li=>li.textContent.includes(name));
      await until("failed-row",failed);
      stage="explain-"+name.split(".")[0];
      check(words.every(word=>failed().textContent.includes(word)));
      // Cancelling discards the partial file, which a failed job keeps.
      const ask=window.confirm;
      window.confirm=()=>true;
      click(failed().querySelector(".cancel"));
      window.confirm=ask;
      await until("cancel-failed",()=>!failed());
    }
    await add("/pause","check.bin",true,"taken");
    stage="explain-name";
    check(id("error").textContent.includes("別の保存名"));
    id("error").textContent="";
  }
  await page("settings");
  const confirm=window.confirm;
  window.confirm=()=>true;
  click(find("#sites button"));
  await until("remove",()=>!id("sites").children.length);
  check(document.activeElement===site.elements.alias);
  click(find("#accounts button"));
  await until("delete-account",()=>!id("accounts").children.length);
  check(document.activeElement===accounts.elements.account);
  window.confirm=confirm;
  await signal("mapped");
  if (desktopTick) {
    stage="window-timer";
    await desktopTick;
    check(!id("workspace").hidden && id("connection").textContent==="接続中");
  }
  await page("queue");
  await add("/busy","background.bin");
  const latest=()=>find("#jobs li:last-child");
  await until("background",()=>id("composer").hidden && latest()?.dataset.state==="running" && latest().querySelector("progress").value>0);
  await signal("transferring");
  await page("history");
  await until("logs",()=>id("log").textContent.includes("転送操作"));
  check(!document.body.textContent.includes("PRIVATE") && !document.body.textContent.includes(code));
  if (config.mode==="desktop") {
    await signal("close");
    return;
  }
  const send = window.fetch;
  window.fetch = (url,options) => url==="/v1/leave" ?
    Promise.resolve(new Response("{}",{status:429})) : send(url,options);
  click(id("leave"));
  await until("busy",()=>id("error").textContent && !id("leave").hasAttribute("aria-disabled"));
  check(!id("workspace").hidden && id("identity").textContent);
  check(!id("revoke").hidden && id("revoke").textContent.includes("revoke "+code));
  window.fetch = send;
  click(id("leave"));
  await until("leave",()=>id("workspace").hidden);
  check(id("workspace").hidden && !id("jobs").children.length && !id("log").children.length);
  check(id("revoke").hidden && !document.body.textContent.includes(code));
  check(!id("accounts").textContent && !id("identity").textContent && !id("finished").textContent);
  await signal("detached");
}
window.addEventListener("load",()=>run().catch(()=>signal("failed-"+stage)));
