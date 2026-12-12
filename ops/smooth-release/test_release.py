import importlib.util,json,tempfile,time,unittest
from pathlib import Path
from unittest.mock import patch
spec=importlib.util.spec_from_file_location("smooth_remote",Path(__file__).with_name("remote.py"));m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)

class ReleaseTests(unittest.TestCase):
 def test_candidate_health_acl_only_adds_exact_host_and_is_idempotent(self):
  raw=b"geo $realip_remote_addr $sub2_direct_probe {\n    default 0;\n    172.30.189.6/32 1;\n}\n"
  changed=m.candidate_health_acl(raw,"172.30.189.4");self.assertIn(b"172.30.189.4/32 1;",changed);self.assertIn(b"172.30.189.6/32 1;",changed);self.assertEqual(m.candidate_health_acl(changed,"172.30.189.4"),changed)
  for ip in ("0.0.0.0","8.8.8.8","172.30.190.2"):
   with self.assertRaises(RuntimeError):m.candidate_health_acl(raw,ip)
 def test_pinned_live_entrypoint_and_arguments_survive_image_defaults(self):
  self.assertEqual(m.startup({"Config":{"Entrypoint":["/app/sub2api"],"Cmd":None}}),(["--entrypoint","/app/sub2api"],[]))
  self.assertEqual(m.startup({"Config":{"Entrypoint":["sh","-c"],"Cmd":["exec /app/sub2api"]}}),(["--entrypoint","sh"],["-c","exec /app/sub2api"]))
  self.assertEqual(m.startup({"Config":{"Entrypoint":None,"Cmd":["/app/sub2api"]}}),(["--entrypoint",""],["/app/sub2api"]))
 def test_repeated_release_preserves_current_private_config_and_prices(self):
  c={"Mounts":[{"Destination":d,"Source":"/host"+d} for d in ("/app/sub2api","/app/resources","/app/data","/run/secrets/sub2-ingress","/app/release-data")]}
  m.validate_release_mounts(c)
  self.assertEqual(m.release_source_path(c,"/app/release-data/config.yaml"),Path("/host/app/release-data/config.yaml"))
  self.assertEqual(m.release_source_path(c,"/app/release-data/pricing"),Path("/host/app/release-data/pricing"))
  self.assertEqual(m.release_source_path(c,"/app/data/config.yaml"),Path("/host/app/data/config.yaml"))
  for path in ("/etc/passwd","/app/release-data-other/config","/app/data/../config.yaml"):
   with self.assertRaises(RuntimeError):m.release_source_path(c,path)
  c["Mounts"].append({"Destination":"/unexpected","Source":"/host/unexpected"})
  with self.assertRaises(RuntimeError):m.validate_release_mounts(c)
 def test_origin_rewrite_is_exact_not_a_port_prefix(self):
  raw=b"proxy_pass http://127.0.0.1:8080/api; proxy_pass http://127.0.0.1:80801;"
  self.assertEqual(m.replace_origin(raw,b"http://127.0.0.1:8080",b"http://127.0.0.1:18182"),b"proxy_pass http://127.0.0.1:18182/api; proxy_pass http://127.0.0.1:80801;")
 def test_pricing_sidecars_survive_first_and_repeated_releases(self):
  shared=self.root/"data";current=self.root/"current";first=self.root/"first";second=self.root/"second"
  for p in (shared,current,first,second):p.mkdir()
  for name in ("qq-bot-rates.token","qq-bot-monitor.json","qq-activity-bridge.token"):(shared/name).write_text("isolated-fixture-"+name)
  (shared/"pages").mkdir();(shared/"pages/custom.html").write_text("fixture page")
  with patch.object(m.os,"chown"):
   m.copy_runtime_sidecars(current,shared,first)
   (first/"qq-bot-rates.token").write_text("rotated-fixture")
   m.copy_runtime_sidecars(first,shared,second)
  self.assertEqual((second/"qq-bot-rates.token").read_text(),"rotated-fixture")
  self.assertEqual((second/"qq-bot-monitor.json").read_bytes(),(shared/"qq-bot-monitor.json").read_bytes())
  self.assertEqual((second/"pages/custom.html").read_bytes(),(shared/"pages/custom.html").read_bytes())
  self.assertEqual((second/"qq-bot-rates.token").stat().st_mode&0o777,0o600)
  self.assertEqual((shared/"qq-bot-rates.token").read_text(),"isolated-fixture-qq-bot-rates.token")
 def test_runtime_sidecars_reject_symlinks(self):
  source=self.root/"source";target=self.root/"target";source.mkdir();target.mkdir()
  (source/"qq-bot-rates.token").symlink_to(self.conf)
  with self.assertRaisesRegex(RuntimeError,"symlink"):m.copy_runtime_sidecars(source,source,target)
 def setUp(self):
  self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup);self.root=Path(self.tmp.name)
  self.conf=self.root/"site.conf";self.original=b"server { location / {proxy_pass http://127.0.0.1:8080; proxy_set_header Upgrade $http_upgrade;} }\n";self.conf.write_bytes(self.original)
  self.s={"root":str(self.root),"old_port":8080,"port":18182,"nginx_sources":[str(self.conf)],"phase":"warmed","old_name":"old","name":"candidate","switch_started":time.time()-120}
 def test_switch_and_exact_hot_rollback_preserve_proxy_headers(self):
  with patch.object(m,"run",return_value="") as run:
   m.rewrite_nginx(self.s,True);self.assertEqual(self.conf.read_bytes(),self.original.replace(b":8080",b":18182"));m.rewrite_nginx(self.s,False);self.assertEqual(self.conf.read_bytes(),self.original)
   self.assertFalse(any("restart" in c.args[0] or "stop" in c.args[0] for c in run.call_args_list))
 def test_rollback_refuses_concurrent_configuration(self):
  with patch.object(m,"run",return_value=""):
   m.rewrite_nginx(self.s,True);self.conf.write_bytes(self.conf.read_bytes()+b"# concurrent\n")
   with self.assertRaisesRegex(RuntimeError,"concurrently"):m.rewrite_nginx(self.s,False)
 def test_switch_failed_config_restores_old_without_restart(self):
  calls=[]
  def run(args,data=None):
   calls.append(args)
   if len(calls)==1:raise RuntimeError("invalid nginx fixture")
   return ""
  with patch.object(m,"warm"),patch.object(m,"refresh_health_acl"),patch.object(m,"current",return_value=("old",8080)),patch.object(m,"run",side_effect=run):
   with self.assertRaisesRegex(RuntimeError,"invalid nginx"):m.switch(self.s)
  self.assertEqual(self.conf.read_bytes(),self.original);self.assertFalse(any("docker" in c for c in calls))
 def test_rollback_does_not_kill_candidate_inflight(self):
  self.s["phase"]="draining"
  with patch.object(m,"run",return_value="") as run,patch.object(m,"control",return_value={"passive":True}),patch.object(m,"inspect",return_value={"State":{"Running":True}}),patch.object(m,"data_unchanged"):
   m.rewrite_nginx(self.s,True);m.rollback(self.s)
   self.assertEqual(self.conf.read_bytes(),self.original);self.assertFalse(any("stop" in c.args[0] for c in run.call_args_list))
 def test_active_old_stream_prevents_stop_or_promotion(self):
  self.s["phase"]="draining"
  with patch.object(m,"data_unchanged"),patch.object(m,"ready"),patch.object(m,"old_connections",return_value=1),patch.object(m.time,"sleep"),patch.object(m,"control") as control,patch.object(m,"run") as run:
   result=m.finish(self.s);self.assertEqual(result["phase"],"draining");control.assert_not_called();run.assert_not_called()
 def test_job_handover_is_prepare_then_stop_then_promote(self):
  self.s["phase"]="draining";order=[]
  def control(s,cmd):
   order.append(cmd);return {"passive":cmd=="prepare","prepared":True,"promoted":cmd=="promote","deferred_jobs":[]}
  def run(args,data=None):order.append("stop");return ""
  with patch.object(m,"STATE",self.root/"active.json"),patch.object(m,"data_unchanged"),patch.object(m,"ready"),patch.object(m,"old_connections",return_value=0),patch.object(m.time,"sleep"),patch.object(m,"control",side_effect=control),patch.object(m,"run",side_effect=run),patch.object(m,"inspect",return_value={"State":{"Running":False}}):
   self.s["commit"]="a"*40;result=m.finish(self.s);self.assertEqual(order,["prepare","stop","promote"]);self.assertEqual(result["state"]["phase"],"complete")
if __name__=="__main__":unittest.main()


class PricingOverrideTests(unittest.TestCase):
 def test_explicit_and_repeated_override_are_exact_and_private(self):
  with tempfile.TemporaryDirectory() as d:
   root=Path(d);active=root/"active";active.mkdir();source=active/"override.json";source.write_text('{"fixture":{"input_cost_per_token":0}}')
   first=root/"first.json";second=root/"second.json";env={"PRICING_OVERRIDE_FILE":"/app/release-data/override.json"};c={"Mounts":[{"Destination":"/app/release-data","Source":str(active)}]}
   before=source.read_bytes()
   with patch.object(m.os,"chown"):
    sha=m.copy_pricing_override(c,env,None,first)
    m.copy_pricing_override(c,{},first,second)
   self.assertEqual(source.read_bytes(),before);self.assertEqual(second.read_bytes(),before);self.assertEqual(sha,m.sha(second));self.assertEqual(second.stat().st_mode&0o777,0o600)
 def test_bad_or_symlink_override_is_not_published(self):
  with tempfile.TemporaryDirectory() as d:
   root=Path(d);bad=root/"bad.json";bad.write_text('[]');link=root/"link";link.symlink_to(bad)
   for source in (bad,link):
    with self.assertRaises(RuntimeError):m.copy_pricing_override({}, {}, source, root/"destination")
   self.assertFalse((root/"destination").exists())
