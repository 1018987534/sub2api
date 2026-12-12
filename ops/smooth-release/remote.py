#!/usr/bin/env python3
"""OVH candidate/traffic/drain/job handover. Never restarts the live owner."""
import fcntl, hashlib, ipaddress, json, os, re, shutil, socket, subprocess, sys, tarfile, tempfile, time
from pathlib import Path
from urllib.request import Request, urlopen
from urllib.error import HTTPError

BASE=Path("/etc/sub2api-releases")
STATE=BASE/"active.json"
def require(value, message):
 if not value: raise RuntimeError(message)
def run(args, data=None):
 p=subprocess.run(args,input=data,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
 if p.returncode: raise RuntimeError("command failed: %s exit=%d stderr_sha=%s"%(args[0],p.returncode,hashlib.sha256(p.stderr).hexdigest()))
 return p.stdout.decode()
def inspect(name):return json.loads(run(["docker","inspect",name]))[0]
def sha(p):
 h=hashlib.sha256()
 with open(p,"rb") as f:
  for b in iter(lambda:f.read(1024*1024),b""):h.update(b)
 return h.hexdigest()
def replace_origin(raw,old,new):return re.sub(re.escape(old)+rb"(?=[/; ])",lambda _:new,raw)
def candidate_health_acl(raw,address):
 ip=ipaddress.ip_address(address);require(ip.version==4 and ip in ipaddress.ip_network("172.30.189.0/24"),"candidate health address outside control network")
 marker=b"geo $realip_remote_addr $sub2_direct_probe {"
 require(raw.count(marker)==1,"health ACL source changed")
 start=raw.index(marker);end=raw.index(b"}",start);rule=("    %s/32 1;"%ip).encode()
 if rule in raw[start:end]:return raw
 return raw[:end]+rule+b"\n"+raw[end:]
def refresh_health_acl(s):
 c=inspect(s["name"]);networks=list(c["NetworkSettings"]["Networks"].values());require(len(networks)==1,"unexpected candidate network")
 p=Path("/etc/nginx/conf.d/sub2api-ovh-migration.conf");raw=p.read_bytes();changed=candidate_health_acl(raw,networks[0]["IPAddress"])
 if changed==raw:return {"health_acl":"already_present","address":networks[0]["IPAddress"]}
 backup=Path(s["root"])/"nginx-health-before.conf";require(not backup.exists(),"health ACL repair already attempted; read back before retry");shutil.copy2(p,backup)
 tmp=p.with_name(p.name+".health-tmp");tmp.write_bytes(changed);shutil.copystat(p,tmp);os.replace(tmp,p)
 try:run(["nginx","-t","-q"]);run(["nginx","-s","reload"])
 except Exception:p.write_bytes(raw);run(["nginx","-t","-q"]);run(["nginx","-s","reload"]);raise
 return {"health_acl":"added_exact_host","address":networks[0]["IPAddress"]}
def save(path,value):
 p=Path(path);tmp=p.with_name(p.name+".tmp");tmp.write_text(json.dumps(value,ensure_ascii=False,indent=2));os.chmod(tmp,0o600);os.replace(tmp,p)
def mount(c,dest):return next(m["Source"] for m in c["Mounts"] if m["Destination"]==dest)
def startup(c):
 entry=c["Config"].get("Entrypoint") or [];command=c["Config"].get("Cmd") or []
 return ["--entrypoint",entry[0] if entry else ""],entry[1:]+command
def identity(c):return {"id":c["Id"],"started":c["State"]["StartedAt"]}
def get(path,port,headers=None):
 req=Request("http://127.0.0.1:%d%s"%(port,path),headers=headers or {})
 try:
  with urlopen(req,timeout=10) as r:return r.status,dict(r.headers),r.read()
 except HTTPError as e:return e.code,dict(e.headers),e.read()
def ready(port,expected=None):
 code,_,body=get("/health/ready",port);j=json.loads(body)
 require(code==200 and j["status"]=="ready" and j["role"]=="control" and re.fullmatch(r"ovh-us-01(?:-r-[a-f0-9]{10})?",j["instance_id"]) and (expected is None or j["instance_id"]==expected) and j["checks"]=={"database":"ok","redis":"ok"},"candidate readiness rejected");return j
def current():
 if STATE.exists():
  active=json.loads(STATE.read_text());return active["name"],active["port"]
 return "sub2api",8080
def nginx_sources():
 raw=run(["nginx","-T"])
 require(not re.search(r"^\s*worker_shutdown_timeout\s+(?!0;)",raw,re.M),"finite nginx worker shutdown could terminate old streams")
 files=[]
 for line in raw.splitlines():
  if line.startswith("# configuration file "):
   p=Path(line[len("# configuration file "):-1]).resolve()
   if p.is_file() and "http://127.0.0.1:" in p.read_text():files.append(str(p))
 return sorted(set(files))
def old_connections(s):
 c=inspect(s["old_name"]);require(c["Id"]==s["old_identity"]["id"],"old container replaced")
 if not c["State"]["Running"]:return 0
 text=run(["nsenter","-t",str(c["State"]["Pid"]),"-n","ss","-Hnt","state","established","( sport = :8080 )"])
 return len(text.splitlines())
def control(s,command):
 return json.loads(run(["docker","exec",s["name"],"/app/sub2api","--release-command",command]))
def data_unchanged(s):
 for name in ("sub2api-ovh-postgres","sub2api-ovh-redis"):require(identity(inspect(name))==s["data"][name],"data container identity changed")
def authority():
 require(os.geteuid()==0 and socket.gethostname()=="ovh-us-01" and os.uname().machine=="x86_64","wrong release host")
def db_read(query):
 name,_=current();c=inspect(name);env=dict(v.split("=",1) for v in c["Config"]["Env"] if "=" in v);db=env["DATABASE_DBNAME"]
 return run(["docker","exec","-i","sub2api-ovh-postgres","sh","-c",'PGOPTIONS="-c default_transaction_read_only=on -c statement_timeout=10000" exec psql -X -qAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1"',"sh",db],query.encode())
def preflight():
 name,port=current();c=inspect(name);ready(port)
 require(db_read("SELECT pg_is_in_recovery();").strip()=="f","database is not primary")
 require(c["Config"]["Labels"].get("org.xiaohondou.data-authority")=="target","wrong app authority")
 require(sha(mount(c,"/app/sub2api"))==sha("/proc/%d/exe"%c["State"]["Pid"]),"mounted program differs from running executable")
 require(not db_read("SELECT count(*) FROM sub2api_plugin_installations WHERE state='enabled';").strip().strip("0"),"enabled plugin requires separate runtime handover")
 return {"old_name":name,"old_port":port,"old_identity":identity(c),"old_binary_sha":sha(mount(c,"/app/sub2api")),"nginx_sources":nginx_sources(),"data":{n:identity(inspect(n)) for n in ("sub2api-ovh-postgres","sub2api-ovh-redis")}}
def warm(s):
 require(db_read("SELECT count(*) FROM sub2api_plugin_installations WHERE state='enabled';").strip()=="0","enabled plugin requires separate runtime handover")
 require(inspect(s["name"])["State"].get("Health",{}).get("Status")=="healthy","candidate Docker health not ready")
 ready(s["port"],s["instance_id"]);j=control(s,"status");require(j["passive"] and not j["promoted"] and len(j["deferred_jobs"])>=25,"candidate background isolation not active")
 secret=Path(mount(inspect(s["name"]),"/run/secrets/sub2-ingress")).read_text().strip()
 headers={"X-Sub2API-Ingress-Node-ID":"ovh-us-01","X-Sub2API-Ingress-Proxy-Token":secret}
 checks={}
 for path,expected in (("/admin/usage",200),("/api/v1/settings/public",200),("/v1/models",401)):
  code,h,b=get(path,s["port"],headers);require(code==expected,"candidate path rejected: %s status=%d"%(path,code));require(h.get("X-Sub2api-Release",h.get("X-Sub2API-Release"))==s["commit"][:10],"candidate response identity mismatch");checks[path]={"status":code,"bytes":len(b),"sha256":hashlib.sha256(b).hexdigest()}
 data_unchanged(s);old=inspect(s["old_name"]);require(identity(old)==s["old_identity"] and sha(mount(old,"/app/sub2api"))==s["old_binary_sha"],"old process changed during warm-up");return {"jobs":j,"routes":checks}
def release_source_path(c,container_path):
 path=Path(container_path);require(path.is_absolute() and ".." not in path.parts,"invalid runtime source path")
 for destination in ("/app/release-data","/app/data"):
  if str(path)==destination or str(path).startswith(destination+"/"):
   return Path(mount(c,destination))/path.relative_to(destination)
 raise RuntimeError("runtime source is outside reviewed data mounts")
def validate_release_mounts(c):
 required={"/app/sub2api","/app/resources","/app/data","/run/secrets/sub2-ingress"}
 actual={m["Destination"] for m in c["Mounts"]}
 require(required<=actual and actual<=required|{"/app/release-data"},"unreviewed application mounts")
def copy_runtime_sidecars(pricing_source,data,destination):
 # These are read on every request from Pricing.DataDir, alongside the catalog.
 # Prefer the current release, with the original shared data as recovery source.
 for name in ("qq-bot-rates.token","qq-bot-monitor.json","qq-activity-bridge.token","pages"):
  source=next((base/name for base in (pricing_source,data) if (base/name).exists()),None)
  if source is None:continue
  require(not source.is_symlink(),"runtime sidecar cannot be a symlink")
  target=destination/name
  if source.is_dir():
   require(all(not p.is_symlink() for p in source.rglob("*")),"runtime sidecar tree cannot contain symlinks")
   shutil.copytree(source,target)
   for p in (target,*target.rglob("*")):os.chown(p,1000,1000)
  else:
   require(source.is_file(),"runtime sidecar must be a regular file")
   shutil.copy2(source,target);os.chmod(target,0o600);os.chown(target,1000,1000)
def copy_pricing_override(c,env,uploaded,destination):
 source=uploaded if uploaded is not None else release_source_path(c,env.get("PRICING_OVERRIDE_FILE",""))
 require(not source.is_symlink() and source.is_file(),"pricing override must be a regular file")
 require(isinstance(json.loads(source.read_text()),dict),"pricing override must be a JSON object")
 shutil.copy2(source,destination);os.chmod(destination,0o600);os.chown(destination,1000,1000)
 require(sha(source)==sha(destination),"pricing override copy changed")
 return sha(destination)
def stage(commit,expected_sha,expected_pricing_sha,expected_override_sha=""):
 require(re.fullmatch(r"[a-f0-9]{40}",commit) and re.fullmatch(r"[a-f0-9]{64}",expected_sha),"invalid artifact identity")
 s=preflight();live=inspect(s["old_name"]);live_env=dict(v.split("=",1) for v in live["Config"]["Env"] if "=" in v)
 require(expected_override_sha or live_env.get("PRICING_OVERRIDE_FILE"),"pricing migration required: supply the reviewed merged --pricing-override before staging")
 if expected_override_sha:require(re.fullmatch(r"[a-f0-9]{64}",expected_override_sha),"invalid pricing override identity")
 require(re.fullmatch(r"[a-f0-9]{64}",expected_pricing_sha),"invalid pricing identity");root=BASE/commit;require(not root.exists(),"release already staged; inspect state instead of replaying stage");BASE.mkdir(mode=0o755,exist_ok=True);root.mkdir(mode=0o755)
 for other in BASE.glob("*/state.json"):
  require(json.loads(other.read_text())["phase"] not in ("staged","warmed","draining"),"another release is unfinished")
 archive=tarfile.open(fileobj=sys.stdin.buffer,mode="r|gz");seen=set();expected_entries={"sub2api-control","model_prices_and_context_window.json"}
 if expected_override_sha:expected_entries.add("pricing-override.json")
 for entry in archive:
  require(entry.name in expected_entries and entry.isfile() and entry.name not in seen,"unexpected archive entry");seen.add(entry.name)
  destination="sub2api" if entry.name=="sub2api-control" else entry.name
  with archive.extractfile(entry) as src,open(root/destination,"wb") as dst:shutil.copyfileobj(src,dst)
 require(seen==expected_entries and sha(root/"sub2api")==expected_sha and sha(root/"model_prices_and_context_window.json")==expected_pricing_sha,"uploaded artifact mismatch");os.chmod(root/"sub2api",0o755)
 require(isinstance(json.loads((root/"model_prices_and_context_window.json").read_text()),dict),"invalid price catalog")
 if expected_override_sha:require(sha(root/"pricing-override.json")==expected_override_sha,"uploaded pricing override mismatch")
 c=inspect(s["old_name"]);s.update(commit=commit,name="sub2api-r-"+commit[:10],instance_id="ovh-us-01-r-"+commit[:10],root=str(root),binary_sha=expected_sha,phase="staged")
 require(c["Config"]["User"]=="1000:1000","application UID changed")
 validate_release_mounts(c)
 image=json.loads(run(["docker","image","inspect",c["Image"]]))[0]
 require(image["Architecture"]=="amd64","candidate image architecture mismatch")
 entrypoint,command=startup(c)
 version_process=subprocess.run([str(root/"sub2api"),"--version"],stdout=subprocess.PIPE,stderr=subprocess.STDOUT);require(version_process.returncode==0 and "commit: "+commit[:10]+"," in version_process.stdout.decode(),"binary commit mismatch")
 networks=list(c["NetworkSettings"]["Networks"]);require(len(networks)==1,"unexpected application networks")
 s["port"]=next(p for p in range(18182,18222) if subprocess.run(["ss","-Hln","sport","=",":"+str(p)],stdout=subprocess.PIPE).stdout==b"")
 private=root/"private";private.mkdir(mode=0o700);os.chown(private,1000,1000)
 env=dict(v.split("=",1) for v in c["Config"]["Env"] if "=" in v)
 data=Path(mount(c,"/app/data"));shutil.copy2(release_source_path(c,env.get("CONFIG_FILE","/app/data/config.yaml")),private/"config.yaml");os.chmod(private/"config.yaml",0o600);os.chown(private/"config.yaml",1000,1000)
 pricing=private/"pricing";pricing.mkdir(mode=0o700);os.chown(pricing,1000,1000)
 pricing_source=release_source_path(c,env.get("PRICING_DATA_DIR","/app/data"))
 for filename in ("model_pricing.json","model_pricing.sha256"):
  if (pricing_source/filename).is_file():shutil.copy2(pricing_source/filename,pricing/filename);os.chown(pricing/filename,1000,1000)
 copy_runtime_sidecars(pricing_source,data,pricing)
 shutil.copytree(mount(c,"/app/resources"),root/"resources")
 shutil.copy2(root/"model_prices_and_context_window.json",root/"resources/model-pricing/model_prices_and_context_window.json")
 s["pricing_sha"]=expected_pricing_sha
 s["pricing_override_sha"]=copy_pricing_override(c,env,root/"pricing-override.json" if expected_override_sha else None,private/"pricing-override.json")
 env=dict(v.split("=",1) for v in c["Config"]["Env"] if "=" in v)
 require(all("\n" not in v and "\r" not in v for v in env.values()),"multiline environment requires a separate protected carrier")
 env.update(INSTANCE_ID=s["instance_id"],SUB2API_RELEASE_MODE="candidate",SUB2API_RELEASE_REVISION=commit,SUB2API_RELEASE_SOCKET="/app/release-data/control.sock",SUB2API_RELEASE_ACTIVE_FILE="/app/release-data/active",CONFIG_FILE="/app/release-data/config.yaml",PRICING_DATA_DIR="/app/release-data/pricing",PRICING_OVERRIDE_FILE="/app/release-data/pricing-override.json",PLUGINS_DATA_DIR="/app/release-data/plugins",LOG_OUTPUT_TO_FILE="false",SERVER_PORT="8080")
 envpath=root/"environment";envpath.write_text("".join(k+"="+v+"\n" for k,v in env.items()));os.chmod(envpath,0o600)
 args=["docker","create","--name",s["name"],"--restart","unless-stopped","--network",networks[0],"--user",c["Config"]["User"],"--security-opt","no-new-privileges:true","--env-file",str(envpath),"--publish","127.0.0.1:%d:8080"%s["port"],"--label","org.xiaohondou.data-authority=target","--label","org.xiaohondou.release="+commit]
 for dest,src in (("/app/sub2api",root/"sub2api"),("/app/resources",root/"resources"),("/app/data",data),("/app/release-data",private),("/run/secrets/sub2-ingress",mount(c,"/run/secrets/sub2-ingress"))):
  args += ["--mount","type=bind,src=%s,dst=%s%s"%(src,dest,",readonly" if dest in ("/app/sub2api","/app/resources","/run/secrets/sub2-ingress") else "")]
 args += entrypoint+["--health-cmd","wget -q -O /dev/null http://127.0.0.1:8080/health/ready || exit 1","--health-interval","5s","--health-timeout","3s","--health-retries","3",c["Image"]]+command
 run(args);save(root/"state.json",s);run(["docker","start",s["name"]])
 deadline=time.monotonic()+90;last=None
 while time.monotonic()<deadline:
  try:result=warm(s);break
  except Exception as e:last=str(e);time.sleep(1)
 else:raise RuntimeError("candidate not warm: "+str(last))
 s["phase"]="warmed";save(root/"state.json",s);return {"state":s,"verification":result}
def rewrite_nginx(s,forward):
 source="http://127.0.0.1:%d"%s["old_port"];target="http://127.0.0.1:%d"%s["port"]
 backups=Path(s["root"])/"nginx-before";backups.mkdir(mode=0o700,exist_ok=True)
 changed=[]
 for name in s["nginx_sources"]:
  p=Path(name);raw=p.read_bytes();old=source.encode();new=target.encode();backup=backups/(hashlib.sha256(name.encode()).hexdigest()+".conf")
  if forward:
   if replace_origin(raw,old,new)==raw:continue
   if backup.exists():require(raw==backup.read_bytes(),"nginx changed since rollback")
   else:shutil.copy2(p,backup)
   data=replace_origin(raw,old,new)
  else:
   if not backup.exists():continue
   require(raw==replace_origin(backup.read_bytes(),old,new),"nginx changed concurrently; refusing overwrite");data=backup.read_bytes()
  tmp=p.with_name(p.name+".release-tmp");tmp.write_bytes(data);shutil.copystat(p,tmp);os.replace(tmp,p);changed.append(name)
 require(changed,"no matching nginx origin references");run(["nginx","-t","-q"]);run(["nginx","-s","reload"]);return changed
def switch(s):
 require(s["phase"]=="warmed","candidate not warmed");warm(s);require(current()==(s["old_name"],s["old_port"]),"active origin changed");refresh_health_acl(s);s["switch_started"]=time.time();save(Path(s["root"])/"state.json",s)
 try:changed=rewrite_nginx(s,True)
 except Exception:
  rewrite_nginx(s,False);raise
 s["phase"]="draining";s["nginx_changed"]=changed;save(Path(s["root"])/"state.json",s);return s
def finish(s):
 require(s["phase"]=="draining","release is not draining");data_unchanged(s);ready(s["port"])
 samples=[]
 for _ in range(3):samples.append(old_connections(s));time.sleep(2)
 if any(samples) or time.time()-s["switch_started"]<60:return {"phase":"draining","old_connections":samples,"state":s}
 # Only after every old connection is gone can historical data cleanup run.
 prepared=control(s,"prepare");require(prepared["passive"] and prepared["prepared"],"candidate preparation failed")
 data_unchanged(s);require(old_connections(s)==0,"old connections reappeared");run(["docker","stop","--time","120",s["old_name"]])
 require(not inspect(s["old_name"])["State"]["Running"],"old owner still running")
 promoted=control(s,"promote");require(not promoted["passive"] and promoted["promoted"] and not promoted["deferred_jobs"],"job ownership not transferred")
 ready(s["port"]);data_unchanged(s);s["phase"]="complete";s["completed"]=time.time();save(Path(s["root"])/"state.json",s);save(STATE,{"name":s["name"],"port":s["port"],"commit":s["commit"],"previous":s["old_name"]});return {"state":s,"jobs":promoted}
def rollback(s):
 require(s["phase"] in ("warmed","draining"),"automatic hot rollback only exists while old owner is still running")
 require(inspect(s["old_name"])["State"]["Running"],"old owner is not available for hot rollback");require(control(s,"status")["passive"],"candidate already owns control jobs")
 if s["phase"]=="draining":rewrite_nginx(s,False)
 s["phase"]="rolled-back";save(Path(s["root"])/"state.json",s);data_unchanged(s);return s

def main():
 authority();action=sys.argv[1];BASE.mkdir(mode=0o755,exist_ok=True)
 # Also hold the existing release lock so old restart tools cannot race.
 name,_=current();old=inspect(name);lockpath=Path(mount(old,"/app/sub2api")).parent/".codex-app-release.lock"
 with open(lockpath,"a") as lock:
  fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
  if action=="preflight":result=preflight()
  elif action=="stage":result=stage(sys.argv[2],sys.argv[3],sys.argv[4],sys.argv[5] if len(sys.argv)>5 else "")
  else:
   commit=sys.argv[2];require(re.fullmatch(r"[a-f0-9]{40}",commit),"invalid commit");s=json.loads((BASE/commit/"state.json").read_text())
   result={"health-acl":lambda:refresh_health_acl(s),"status":lambda:{"state":s,"old_connections":old_connections(s),"jobs":control(s,"status")},"switch":lambda:switch(s),"finish":lambda:finish(s),"rollback":lambda:rollback(s)}[action]()
  print(json.dumps(result,ensure_ascii=False))
if __name__=="__main__":
 try:main()
 except Exception as e:print(json.dumps({"error":str(e)}));sys.exit(1)

