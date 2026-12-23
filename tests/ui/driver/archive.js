"use strict";
// Exercise the packaged origin in a fresh browser. Its HTTP responses are not rewritten.
const {spawn} = require("node:child_process");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const [url, origin, digest, chrome, ...args] = process.argv.slice(2);
if (![url, origin].every(x => /^http:\/\/127\.0\.0\.1:\d+$/.test(x)) || !/^[0-9a-f]{64}$/.test(digest)) process.exit(2);
const child = spawn(chrome, [...args, "--remote-debugging-pipe", "about:blank"],
  {stdio:["ignore", "ignore", "ignore", "pipe", "pipe"]});
let sequence=0, sessionId, pending=Buffer.alloc(0), finished=false;
const callbacks = new Map();
function stop(ok) {
  if (finished) return;
  finished=true;
  child.kill();
  process.exitCode=ok ? 0 : 1;
  clearTimeout(deadline);
}
const deadline=setTimeout(()=>stop(false),120000);
process.on("SIGTERM",()=>stop(false));
child.on("exit",()=>stop(false));
child.on("error",()=>stop(false));
function send(method,params={}) {
  const id=++sequence;
  return new Promise((resolve,reject)=>{
    callbacks.set(id,r=>r.error ? reject(new Error(method)) : resolve(r.result));
    child.stdio[3].write(JSON.stringify({id,method,params,sessionId})+"\0");
  });
}
child.stdio[4].on("data",chunk=>{
  pending=Buffer.concat([pending,chunk]);
  for(let end;(end=pending.indexOf(0))>=0;){
    const r=JSON.parse(pending.subarray(0,end).toString("utf8"));
    pending=pending.subarray(end+1);
    if (r.id) {
      callbacks.get(r.id)?.(r);
      callbacks.delete(r.id);
    }
    if (r.sessionId !== sessionId || r.method!=="Runtime.bindingCalled" || r.params.name!=="jd2jSignal") continue;
    const event=r.params.payload;
    if (!/^(ready|pair-[A-Z2-7]{10}|configured|paused|aliased|mapped|transferring|detached|failed-[a-z-]+|failed-released-[0-9]{3})$/.test(event)) return stop(false);
    console.log(event);
    if (event==="detached" || event.startsWith("failed-")) stop(event==="detached");
  }
});
(async()=>{
  const {targetId}=await send("Target.createTarget",{url:"about:blank"});
  ({sessionId}=await send("Target.attachToTarget",{targetId,flatten:true}));
  await send("Page.enable");
  await send("Runtime.enable");
  await send("Runtime.addBinding",{name:"jd2jSignal"});
  const config=JSON.stringify({mode:"browser",origin,digest});
  const probe=readFileSync(join(__dirname,"probe.js"),"utf8");
  await send("Page.addScriptToEvaluateOnNewDocument",{
    source:"(()=>{if (location.origin === "+JSON.stringify(url)+") { const config="+config+"; config.notify=jd2jSignal;\n"+probe+"\n}})()"
  });
  await send("Page.navigate",{url});
})().catch(()=>stop(false));
