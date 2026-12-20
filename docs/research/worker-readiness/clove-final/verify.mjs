import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, writeFileSync, appendFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
const root = resolve(process.argv[2] || ".");
const driver = join(root, "driver");
const scripts = join(driver, ".github/scripts");
const lab = readFileSync(join(root, "lab.txt"), "utf8").trim();
const image = readFileSync(join(root, "image.id"), "utf8").trim();
const profile = "coord810", context = "colima-coord810";
const repo = join(root, "verify-work");
const bin = join(root, "bin");
mkdirSync(bin, { recursive: true });
const stub = readFileSync(join(scripts, "fixtures/synthetic-client.mjs"), "utf8");
const review = {ciAssessment:"Synthetic review, no CI.",abortReason:null,findings:[{summary:"Change fixture text to fixed.",file:"fixture811.txt",line:1,disposition:"agent-fixable",fixModel:"gpt-6-luna",fixEffort:"low"}]};
writeFileSync(join(bin, "codex"), stub.replace('console.log("OUTCOME: complete");',
  `console.log(args.includes("--output-schema") ? ${JSON.stringify(JSON.stringify(review))} : "OUTCOME: complete");`), {mode:0o700});
writeFileSync(join(bin,"claude"),"#!/bin/sh\nexit 1\n",{mode:0o700});
execFileSync("git", ["clone", "-q", "--no-local", "--no-tags", join(root, "work"), repo]);
const git = (...args) => execFileSync("git", ["-c", "user.name=fixture", "-c", "user.email=worker@example.invalid", ...args], {cwd:repo,encoding:"utf8"}).trim();
const base = "169f83622703627689f865886d1b7614ee53a10e";
git("config","user.name","Fixture");git("config","user.email","worker@example.invalid");git("config","commit.gpgsign","false");
git("update-ref", "refs/remotes/origin/main", base);
git("checkout", "-q", "--detach", base);
const env = useClove => ({ ...process.env, PATH:bin+":"+process.env.PATH, DOCKER_CONTEXT:context,
  AGENT_CLOVE_PROFILE:useClove?profile:"", AGENT_CLOVE_DIR:lab,
  AGENT_EXCHANGE:"0", AGENT_IMAGE:image, GH_TOKEN:"fixture-only", PRODUCTION_KEY:"fixture-only" });
const docker = (...args) => execFileSync("docker", ["--context",context,...args], {encoding:"utf8"}).trim();
const ssh = (...args) => execFileSync("colima", ["ssh","--profile",profile,"--",...args], {encoding:"utf8"}).trim();
const cloveCheck = 'test -d /base; test ! -w /base; test -d web/node_modules; test ! -e /var/run/docker.sock; test -z "$(git remote)"';
const standardCheck = 'test ! -e /base; test ! -e web/node_modules';
const scratch = join(driver,".scratch");
mkdirSync(scratch,{recursive:true});
function runPublisher(ticket, phase, useClove, body) {
  const d = mkdtempSync(join(root,"publish-"));
  const prompt=join(d,"prompt"), out=join(d,"out");
  const head=git("rev-parse","HEAD"), currentBase=git("rev-parse","origin/main");
  writeFileSync(prompt,`SYNTHETIC_RESPONSE\nset -euo pipefail\ntest "$(git rev-parse HEAD)" = ${head}\ntest "$(git rev-parse origin/main)" = ${currentBase}\n${useClove?cloveCheck:standardCheck}\n${body}\necho 'fixture checks passed'`);
  const args=[join(scripts,"agent-publisher.mjs"),phase,"test/repo",String(ticket),"","main",phase==="review"?"review":phase==="implement"?"implement":"fix","fixture","low",prompt,out,"codex"];
  const run=()=>spawnSync(process.execPath,args,{cwd:repo,encoding:"utf8",env:{...env(useClove),RUNNER_TEMP:d}});
  const pending=run();
  assert.equal(pending.status,77,phase+" expected publication gate\n"+pending.stdout+pending.stderr);
  assert.match(pending.stderr,/Publication paused/);
  assert.equal(git("rev-parse","HEAD"),head);
  const previews=join(scratch,"agent-output-previews","ticket-"+ticket);
  const file=join(previews,readdirSync(previews).find(f=>f.startsWith(phase+"-")));
  const receipt=JSON.parse(readFileSync(file,"utf8"));
  assert.equal(receipt.task.head,head);
  appendFileSync(join(scratch,"approved-agent-outputs"),receipt.digest+"\n");
  const approved=run();
  assert.equal(approved.status,0,phase+" approved\n"+approved.stdout+approved.stderr);
  if(phase==="review"){assert.equal(git("rev-parse","HEAD"),head);assert.deepEqual(JSON.parse(readFileSync(out)),review);}
  else{assert.notEqual(git("rev-parse","HEAD"),head);assert.equal(git("show","HEAD:fixture811.txt"),phase==="implement"?"implemented":"fixed");}
  console.log("publication",useClove?"clove":"standard",phase,"gate, approval and import PASS");
  return receipt.result.patch;
}
const patches=[];
for(const [ticket,useClove] of [[42,false],[43,true]]){
  git("checkout","-q","-B","ticket/"+ticket,base);
  patches.push(runPublisher(ticket,"implement",useClove,"echo implemented > fixture811.txt; git add fixture811.txt; git commit -qm fixture; echo 'fixture body' > .scratch/pr-body.md"));
  runPublisher(ticket,"review",useClove,"test \"$(cat fixture811.txt)\" = implemented; test -n \"$(git diff origin/main HEAD -- fixture811.txt)\"");
  patches.push(runPublisher(ticket,"fix",useClove,"echo fixed > fixture811.txt; git commit -qam fix"));
}
assert.equal(patches[0],patches[2]);assert.equal(patches[1],patches[3]);
console.log("standard and Clove publication patches identical");
git("checkout","-q","--detach",base);
function attempt(label,useClove,body,phase="implement",directory=lab) {
  const d=mkdtempSync(join(root,"attempt-"));const prompt=join(d,"prompt");
  const head=git("rev-parse","HEAD"),currentBase=git("rev-parse","origin/main");
  writeFileSync(join(d,"agent-task.json"),JSON.stringify({ticket:"42",phase,head,base:currentBase,baseBranch:"main",image}));
  writeFileSync(prompt,`SYNTHETIC_RESPONSE\nset -euo pipefail\ntest "$(git rev-parse HEAD)" = ${head}\ntest "$(git rev-parse origin/main)" = ${currentBase}\n${body}\necho 'fixture checks passed'`);
  const result=spawnSync(process.execPath,[join(scripts,"agent-worker.mjs"),"implement","codex","fixture","",prompt,join(d,"out")],{cwd:repo,encoding:"utf8",env:{...env(useClove),AGENT_CLOVE_DIR:directory,RUNNER_TEMP:d}});
  assert.equal(result.status,0,label+"\n"+result.stderr+result.stdout);
  console.log(label,"PASS",result.stderr.trim());
  return JSON.parse(readFileSync(join(d,"agent-changes.json"),"utf8")).patch;
}
function change(path,text){writeFileSync(join(repo,path),text);git("add",path);git("commit","-qm","fixture change");}
for(const path of ["web/package.json","web/package-lock.json"]){
  git("reset","--hard",base);
  change(path,readFileSync(join(repo,path),"utf8")+"\n");
  attempt("changed "+path,true,cloveCheck+'; test -f "$HOME/.npm-seeded"; cd web; npm run typecheck');
}
git("reset","--hard",base);
const packagePath="web/package.json";
const manifest=JSON.parse(readFileSync(join(repo,packagePath)));
manifest.scripts.preinstall="touch /tmp/lifecycle-ran";
change(packagePath,JSON.stringify(manifest));
attempt("lifecycle fallback no pre-provider execution",true,standardCheck+'; test ! -e /tmp/lifecycle-ran; cd web; agent-web-install; test -e /tmp/lifecycle-ran; npm run typecheck');
git("reset","--hard",base); change(packagePath,"{invalid");
attempt("invalid manifest fallback",true,standardCheck);
git("reset","--hard",base);
attempt("missing lab fallback",true,standardCheck,"implement","/var/tmp/flip-clove.nonexistentfixture");
console.log("manifest and unavailable-lab checks complete");
// Two real provider attempts run in independent containers. Observe their
// markers through exact, trusted reservation paths, then kill only A.
function launch(label,body) {
  const d=mkdtempSync(join(root,"parallel-"));const prompt=join(d,"prompt");
  writeFileSync(join(d,"agent-task.json"),JSON.stringify({ticket:"42",phase:"implement",head:base,base,baseBranch:"main",image}));
  writeFileSync(prompt,`SYNTHETIC_RESPONSE\nset -euo pipefail\n${cloveCheck}\n${body}\necho 'fixture checks passed'`);
  const proc=spawn(process.execPath,[join(scripts,"agent-worker.mjs"),"implement","codex","fixture","",prompt,join(d,"out")],{cwd:repo,env:{...env(true),RUNNER_TEMP:d},stdio:["ignore","pipe","pipe"]});
  let stdout="",stderr="";proc.stdout.on("data",c=>stdout+=c);proc.stderr.on("data",c=>stderr+=c);
  const done=new Promise(resolve=>proc.on("exit",(status,signal)=>resolve({status,signal,stdout,stderr})));
  return {proc,done,label};
}
const ids=()=>docker("ps","-q","--no-trunc","--filter","label=flip.lab="+lab).split("\n").filter(Boolean);
const nameOf=id=>docker("inspect","--format","{{.Name}}",id).slice(1);
const reservation=id=>{
  const n=nameOf(id);assert.match(n,/^flip809-[ab]-[0-9a-f]{32}$/);return join(lab,"seed.clove",n);
};
async function marker(id,file){
  const path=join(reservation(id),"seed",".scratch",file);
  for(let i=0;i<100;i++){
    try{ssh("test","-f",path);return;}
    catch{await delay(100);}
  }
  throw Error("worker marker not reached: "+file);
}
async function waitIds(n){
  for(let i=0;i<100;i++){const list=ids();if(list.length===n)return list;await delay(100);}
  throw Error("expected "+n+" active fixture workers");
}
const a=launch("A",'echo a > web/node_modules/.worker-a; git branch private-a; git config local.flag a; echo a > .scratch/a-ready; sleep 60');
const [aId]=await waitIds(1); await marker(aId,"a-ready");
const aReservation=reservation(aId);
// Deliberately lower only the fixture A's quota; an additional attempt must
// fall back before provider work, leaving A usable.
ssh("sudo","-n","btrfs","qgroup","limit","1G",aReservation);
try{attempt("quota accounting fallback",true,standardCheck);}
finally{ssh("sudo","-n","btrfs","qgroup","limit","2G",aReservation);}
const b=launch("B",'test ! -e web/node_modules/.worker-a; test -z "$(git branch --list private-a)"; test -z "$(git config --get local.flag || true)"; echo b > web/node_modules/.worker-b; echo b > .scratch/b-ready; sleep 15; test "$(cat web/node_modules/.worker-b)" = b');
const peers=await waitIds(2);const bId=peers.find(id=>id!==aId);assert.ok(bId);await marker(bId,"b-ready");
writeFileSync(join(root,"live-quotas.txt"),ssh("sudo","-n","btrfs","qgroup","show","-re",join(lab,"seed.clove"))+"\n");
writeFileSync(join(root,"live-pool.txt"),ssh("sudo","-n","btrfs","filesystem","usage",join(lab,"seed.clove"))+"\n");

a.proc.kill("SIGKILL");assert.equal((await a.done).signal,"SIGKILL");
// A killed driver leaves a live bounded container. Stop precisely that
// abandoned container, then trigger normal admission to reap its reservation.
docker("rm","-f",aId);
attempt("restart reaps abandoned A while B is live",true,cloveCheck+'; test ! -e web/node_modules/.worker-a; test ! -e web/node_modules/.worker-b; test -z "$(git branch --list private-a)"');
assert.ok(ids().includes(bId));
try{ssh("test","-e",aReservation);assert.fail("abandoned A reservation survived");}catch(error){assert.notEqual(error.code,"ERR_ASSERTION");}
const bResult=await b.done;assert.equal(bResult.status,0,bResult.stderr+bResult.stdout);
assert.deepEqual(ids(),[]);
for(let i=0;i<2;i++)ssh("env","HOME="+lab,"FLIP_CLOVE_RUNNER=1","python3",join(lab,"worker.py"),"reap");
console.log("concurrent real workers, quota fallback, killed driver/restart and repeat reap PASS");

// Move the trusted base and create an actual conflicting ticket. Both
// standard and stale-seed fallback must resolve to the same patch, then a
// newly prepared seed must resolve the same conflict with a private checkout.
git("reset","--hard",base);
const original=readFileSync(join(repo,"AGENTS.md"),"utf8");
change("AGENTS.md",original+"\nTICKET\n");
const ticketHead=git("rev-parse","HEAD");
git("reset","--hard",base);
change("AGENTS.md",original+"\nBASE\n");
const moved=git("rev-parse","HEAD");
git("update-ref","refs/remotes/origin/main",moved);
git("reset","--hard",ticketHead);
const conflictScript='test -n "$(git ls-files -u)"; echo resolved > AGENTS.md; git add AGENTS.md; git commit -q --no-edit; test "$(git rev-parse HEAD^2)" = '+moved;
const standardConflict=attempt("actual conflict standard",false,standardCheck+"; "+conflictScript,"conflict");
assert.equal(attempt("stale base fallback",true,standardCheck+"; "+conflictScript,"conflict"),standardConflict);
const prep=(...args)=>execFileSync(process.execPath,[join(scripts,"clove/prepare-worker.mjs"),profile,...args],{cwd:repo,encoding:"utf8",env:env(false)}).trim();
const refreshStarted=performance.now();
prep("--discard",lab);
const discardMs=performance.now()-refreshStarted;
const setupStarted=performance.now();
const refreshed=prep(image);
const setupMs=performance.now()-setupStarted;
writeFileSync(join(root,"refresh.json"),JSON.stringify({oldBase:base,moved,refreshed,discardMs,setupMs,totalMs:discardMs+setupMs},null,2)+"\n");
try{
  assert.equal(attempt("actual conflict refreshed Clove",true,cloveCheck+"; "+conflictScript,"conflict",refreshed),standardConflict);
  git("reset","--hard",moved);
  attempt("fresh refreshed worker",true,cloveCheck+'; test ! -e web/node_modules/.worker-a; test ! -e web/node_modules/.worker-b; test ! -e fixture811.txt',"implement",refreshed);
}finally{
  const start=performance.now();prep("--discard",refreshed);
  const record=JSON.parse(readFileSync(join(root,"refresh.json")));record.finalDiscardMs=performance.now()-start;
  writeFileSync(join(root,"refresh.json"),JSON.stringify(record,null,2)+"\n");
}
console.log("moved base, real conflict patch parity, refresh and cleanup PASS");
