"use strict";
const find = selector => document.querySelector(selector);
const id = name => document.getElementById(name);
const signal = event => fetch("/probe/" + event, {credentials:"omit",cache:"no-store"});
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
      if (id("error").textContent || condition()) finish(!id("error").textContent);
    });
    const timer = setTimeout(()=>finish(false),25000);
    observer.observe(document.body,{subtree:true,childList:true,attributes:true});
  });
}
function click(element) {
  check(element && !element.disabled && element.getClientRects().length);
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
function add(path,name) {
  click(id("add"));
  const form = id("composer");
  check(document.activeElement===form.elements.url && form.elements.url.type==="password");
  form.elements.url.value=config.origin+path+"?signed=PRIVATE";
  form.elements.name.value=name;
  form.elements.sha256.value=config.digest;
  click(form.querySelector(".primary"));
}
async function run() {
  check(id("address").textContent===location.origin);
  check(id("connect").offsetWidth && getComputedStyle(id("workspace")).display==="none");
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth);
  await signal("ready");
  if (config.mode==="bench") return;
  stage="labels";
  check(document.documentElement.lang==="ja" && id("notice").getAttribute("role")==="status");
  check(id("error").getAttribute("role")==="alert");
  for (const field of document.querySelectorAll("input,select")) check(field.labels.length);
  for (const b of document.querySelectorAll("button")) check(b.textContent.trim()||b.hasAttribute("aria-label"));
  stage="connect";
  click(id("connect"));
  await until("challenge",()=>id("grant").textContent.length);
  const code=id("grant").textContent.split(" ")[1];
  check(/^[A-Z2-7]{10}$/.test(code));
  await signal("pair-"+code);
  await until("login",()=>id("identity").textContent==="管理者" && id("plugin-list").children.length===2);
  await page("settings");
  const settings=id("defaults");
  await until("settings",()=>settings.elements.parts.value==="1" && !find('[data-page="settings"]').disabled);
  settings.elements.priority.value="4";
  click(settings.querySelector(".primary"));
  await until("save",()=>id("notice").textContent.includes("適用"));
  const accounts=id("account");
  accounts.elements.account.value="testreader";
  click(accounts.querySelector(".primary"));
  await until("account",()=>id("accounts").textContent.includes("testreader"));
  await page("plugins");
  const plugin='[data-plugin="example-crawler"]';
  click(find(plugin+" button"));
  await until("enable",()=>find(plugin+" .primary"));
  click(find(plugin+" .primary"));
  await until("preview",()=>id("notice").textContent.includes("example.bin"));
  await page("history");
  await until("audit",()=>id("log").textContent.includes("動作確認"));
  check(!document.body.textContent.includes(code));
  await page("queue");
  add("/pause","check.bin");
  const row=()=>find("#jobs li");
  await until("progress",()=>row()?.dataset.state==="running" && row().querySelector("progress").value>0);
  const progress=row().querySelector("progress");
  check(progress.value<100 && progress.getAttribute("aria-label").includes("check.bin"));
  check(!document.body.textContent.includes("PRIVATE") && !id("composer").elements.url.value);
  check(document.documentElement.scrollWidth <= document.documentElement.clientWidth);
  click(row().querySelector(".change"));
  await until("pause",()=>row()?.dataset.state==="paused" && !row().querySelector(".change").disabled);
  await signal("paused");
  click(row().querySelector(".change"));
  await until("resume",()=>id("finished").textContent==="1" && id("notice").textContent.includes("check.bin"));
  await page("done");
  check(row().dataset.state==="complete" && row().querySelector("progress").value===100);
  await page("queue");
  add("/busy","background.bin");
  await until("background",()=>row()?.dataset.state==="running" && row().querySelector("progress").value>0);
  await page("history");
  await until("logs",()=>id("log").textContent.includes("転送操作"));
  check(!document.body.textContent.includes("PRIVATE") && !document.body.textContent.includes(code));
  click(id("leave"));
  check(id("workspace").hidden && !id("jobs").children.length && !id("log").children.length);
  check(!id("accounts").textContent && !id("identity").textContent && !id("finished").textContent);
  await signal("detached");
}
window.addEventListener("load",()=>run().catch(()=>signal("failed-"+stage)));
