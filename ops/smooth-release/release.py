#!/usr/bin/env python3
"""Pinned-source client for staged, non-restarting OVH releases."""
import argparse,hashlib,json,os,shlex,subprocess,sys,tarfile
from pathlib import Path
def call(args):return subprocess.check_output(args,text=True).strip()
def main():
 p=argparse.ArgumentParser();p.add_argument("action",choices=["preflight","stage","status","switch","finish","rollback","health-acl"]);p.add_argument("--commit");p.add_argument("--repo",type=Path);p.add_argument("--binary",type=Path);p.add_argument("--pricing-override",type=Path);p.add_argument("--output",type=Path);a=p.parse_args()
 if a.action!="preflight" and (not a.commit or len(a.commit)!=40):p.error("exact 40-character --commit required")
 if a.action in ("stage","switch"):
  if a.repo is None:p.error("--repo main checkout required")
  if call(["git","-C",str(a.repo),"symbolic-ref","--short","HEAD"])!="main":p.error("release source must be main")
  if call(["git","-C",str(a.repo),"status","--porcelain=v1"]):p.error("release checkout must be clean")
  if call(["git","-C",str(a.repo),"rev-parse","HEAD"])!=a.commit:p.error("release checkout changed")
  if call(["git","-C",str(a.repo),"ls-remote","--exit-code","cdy","refs/heads/main"]).split()[0]!=a.commit:p.error("cdy/main advanced; review and rebuild")
  if (a.repo/"ops/smooth-release/remote.py").read_bytes()!=Path(__file__).with_name("remote.py").read_bytes():p.error("release executor differs from approved source")
 skills=Path(os.environ.get("CODEX_SKILLS_ROOT",str(Path.home()/".agents/skills")))
 arguments=[a.action]
 if a.commit:arguments.append(a.commit)
 if a.action=="stage":
  if a.binary is None:p.error("--binary required")
  version=(a.repo/"backend/cmd/server/VERSION").read_text().strip()
  subprocess.run(["bash",str(skills/"sub2api-vps-release/scripts/verify_release_artifact.sh"),"--binary",str(a.binary),"--version",version,"--commit",a.commit[:10],"--frontend-mode","embedded"],check=True,stdout=sys.stderr)
  arguments.append(hashlib.file_digest(a.binary.open("rb"),"sha256").hexdigest())
  pricing=a.repo/"backend/resources/model-pricing/model_prices_and_context_window.json"
  arguments.append(hashlib.file_digest(pricing.open("rb"),"sha256").hexdigest())
  if a.pricing_override:
   if a.pricing_override.is_symlink() or not isinstance(json.loads(a.pricing_override.read_text()),dict):p.error("reviewed pricing override must be a regular JSON object file")
   arguments.append(hashlib.file_digest(a.pricing_override.open("rb"),"sha256").hexdigest())
  else:arguments.append("")
 source=Path(__file__).with_name("remote.py").read_text()
 command="sudo -n python3 -c "+shlex.quote(source)+" "+" ".join(shlex.quote(v) for v in arguments)
 process=subprocess.Popen(["node",str(skills/"pwd-xiaofanqie-login/scripts/ssh-login.mjs"),"run","debian@147.135.37.51:22",command],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
 if a.action=="stage":
  with tarfile.open(fileobj=process.stdin,mode="w|gz") as archive:
   archive.add(a.binary,arcname="sub2api-control",recursive=False)
   archive.add(pricing,arcname="model_prices_and_context_window.json",recursive=False)
   if a.pricing_override:archive.add(a.pricing_override,arcname="pricing-override.json",recursive=False)
 process.stdin.close();process.stdin=None
 out,err=process.communicate();result=json.loads(out)
 if a.output:a.output.write_text(json.dumps(result,ensure_ascii=False,indent=2)+"\n")
 print(json.dumps(result,ensure_ascii=False))
 if err:sys.stderr.write(err.decode())
 sys.exit(process.returncode)
if __name__=="__main__":main()

