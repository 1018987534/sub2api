// Deterministic, reference-calibrated heuristics. No network, AI or labels.
export const VERSION = 'pelican-rules-0.1.0';
export const GENERATION = { model: 'gpt-6.3-astra', reasoning_effort: 'high' };
export const mean = a => a.length ? a.reduce((s,x)=>s+x,0)/a.length : 0;
export const dist = (a,b) => Math.hypot(a[0]-b[0],a[1]-b[1]);
const rgb = s => (s?.match(/[\d.]+/g)||[]).slice(0,3).map(Number);
const warm = s => { const [r,g,b]=rgb(s); return r>160 && g>65 && g<235 && b<145 && r>g*1.05; };
const white = s => { const [r,g,b]=rgb(s); return r>205 && g>210 && b>195 && Math.max(r,g,b)-Math.min(r,g,b)<70; };
const width = s => s.box[2]-s.box[0], height = s => s.box[3]-s.box[1];
const near = (shape,p) => Math.min(...shape.points.map(x=>dist(x,p)));
const short = n => Number.isFinite(n) ? Number(n.toFixed(4)) : null;
const strokeVisible = s => s.stroke !== 'none' && s.strokeOpacity > .1 && s.opacity > .1 && s.strokeWidth >= 1;
const fillVisible = s => s.fill !== 'none' && s.fillOpacity > .1 && s.opacity > .1;

export function geometryChecks(frames, period) {
  const first=frames[0].filter(Boolean), checks=[];
  const add=(id,passed,observed)=>checks.push({id,passed:Boolean(passed),observed});
  const rounds=first.filter(s=>s.radius>65 && s.radius<220 && s.exposed>.015 && (strokeVisible(s)||fillVisible(s)));
  const pairs=[];
  for (let i=0;i<rounds.length;i++) for (let j=i+1;j<rounds.length;j++) {
    const [a,b]=[rounds[i],rounds[j]].sort((x,y)=>x.center[0]-y.center[0]);
    const r=(a.radius+b.radius)/2, span=b.center[0]-a.center[0];
    if (span>r*2.5 && span<r*6 && Math.abs(a.center[1]-b.center[1])<r*.2 && Math.abs(a.radius-b.radius)<r*.15 && a.center[1]>400) pairs.push({a,b,r,span});
  }
  const pair=pairs.sort((a,b)=>b.r-a.r)[0];
  add('two_visible_wheels',pair,pair?{radius:short(pair.r),centers:[pair.a.center,pair.b.center]}:null);
  if (!pair) return {checks,chainIDs:[]};
  const {a,b,r,span}=pair, axle=(a.center[1]+b.center[1])/2;
  const tracks=id=>frames.map(f=>f[id]);
  const validTrack=id=>tracks(id).every(Boolean);
  const between=s=>s.center[0]>a.center[0]+r*.6 && s.center[0]<b.center[0]-r*.5;
  const tubes=first.filter(s=>strokeVisible(s) && width(s)>r*.2 && width(s)<span*1.3 && height(s)>r*.2 && s.box[1]<axle-r*.4 && s.box[3]<axle+r*.3 && s.center[0]>a.center[0]+r*.25 && s.center[0]<b.center[0]+r*.3 && s.exposed>.015);
  const connected=tubes.filter(s=>near(s,a.center)<r*.25);
  for(let i=0;i<connected.length;i++)for(const s of tubes)if(!connected.includes(s)&&s.points.some(p=>near(connected[i],p)<r*.22))connected.push(s);
  add('frame_reaches_both_hubs',connected.some(s=>near(s,b.center)<r*.25),{connectedTubes:connected.length,candidates:tubes.length});
  const beaks=first.filter(s=>fillVisible(s) && warm(s.fill) && width(s)>r*1.1 && width(s)>height(s)*2.4 && s.center[1]<axle-r*1.5 && s.exposed>.06);
  const bodies=first.filter(s=>fillVisible(s) && white(s.fill) && width(s)>r*1.2 && height(s)>r*.7 && s.center[1]<axle-r && s.exposed>.03);
  const pouches=first.filter(s=>fillVisible(s) && warm(s.fill) && height(s)>r*.4 && width(s)>r*1.1 && s.center[1]<axle-r*1.5 && s.exposed>.05);
  add('white_bird_long_warm_beak',beaks.length && bodies.length,{beaks:beaks.length,whiteParts:bodies.length});
  add('large_warm_pouch',pouches.length,{candidates:pouches.length});
  function orbit(s) {
    if (!validTrack(s.id)) return null;
    const points=tracks(s.id).slice(0,-1).map(x=>x.center);
    const center=[mean(points.map(p=>p[0])),mean(points.map(p=>p[1]))];
    const radii=points.map(p=>dist(p,center)), radius=mean(radii);
    let turn=0;
    for(let i=1;i<points.length;i++){
      let d=Math.atan2(points[i][1]-center[1],points[i][0]-center[0])-Math.atan2(points[i-1][1]-center[1],points[i-1][0]-center[0]);
      while(d>Math.PI)d-=Math.PI*2; while(d< -Math.PI)d+=Math.PI*2; turn+=d;
    }
    return {s,points,center,radius,turn,variance:Math.max(...radii.map(x=>Math.abs(x-radius)))/radius,closure:dist(tracks(s.id)[0].center,tracks(s.id).at(-1).center)};
  }
  const footOrbits=first.filter(s=>s.tag==='path' && fillVisible(s) && warm(s.fill) && between(s) && width(s)<r*.85 && width(s)>r*.3 && height(s)>r*.1 && height(s)<r*.6 && s.center[1]>axle-r && s.exposed>.03).map(orbit).filter(o=>o && o.radius>r*.25 && o.radius<r*.8 && o.variance<.12 && Math.abs(o.turn)>5 && o.closure<r*.08);
  const feet=[];
  for(const f of footOrbits.sort((x,y)=>width(y.s)-width(x.s))) if(!feet.some(g=>mean(f.points.map((p,i)=>dist(p,g.points[i])))<r*.15)) feet.push(f);
  let footPair;
  for(const f of feet) for(const g of feet) if(f!==g && dist(f.center,g.center)<r*.3 && Math.abs(f.radius-g.radius)<r*.15 && mean(f.points.map((p,i)=>dist(p,g.points[i])))>Math.min(f.radius,g.radius)*1.7) footPair=[f,g];
  add('two_opposite_circular_feet',footPair,{period,orbits:feet.map(f=>({center:f.center.map(short),radius:short(f.radius),turn:short(f.turn),closure:short(f.closure)}))});
  // A crank hub must be independently visible even when feet are absent.
  const hubs=first.filter(s=>s.radius>r*.12 && s.radius<r*.45 && between(s) && Math.abs(s.center[1]-axle)<r*.55 && s.exposed>.015);
  const hub=footPair?[mean(footPair.map(f=>f.center[0])),mean(footPair.map(f=>f.center[1]))]:hubs.sort((x,y)=>y.radius-x.radius)[0]?.center;
  const frontGear=hub && hubs.find(s=>dist(s.center,hub)<r*.28);
  add('visible_front_chainring',frontGear,{center:hub||null,candidates:hubs.length});
  const rearGears=first.filter(s=>s.radius>r*.12 && s.radius<r*.35 && dist(s.center,a.center)<r*.12 && s.exposed>.015 && (strokeVisible(s)||fillVisible(s)));
  add('visible_rear_sprocket',rearGears.length,{candidates:rearGears.length});
  let chains=[];
  if(hub) {
    // A closed, thin, elongated loop must pass above AND below the rear hub
    // and crank hub. A frame line or a short label cannot satisfy this gate.
    const ring=r*.18;
    chains=first.filter(s=>s.tag==='path' && s.closed && strokeVisible(s) && s.strokeWidth>=2 && s.strokeWidth<=r*.12 && s.exposed>.025 && width(s)>dist(a.center,hub)*.85 && width(s)<dist(a.center,hub)*1.65 && height(s)>ring*1.5 && height(s)<r*.95 && Math.abs(s.center[1]-(a.center[1]+hub[1])/2)<r*.3).filter(s=>{
      const reaches=(p,sign)=>Math.min(...s.points.filter(q=>sign*(q[1]-p[1])>ring*.35).map(q=>Math.abs(q[0]-p[0])))<ring*1.3;
      return reaches(a.center,-1)&&reaches(a.center,1)&&reaches(hub,-1)&&reaches(hub,1) && near(s,a.center)>ring*.3;
    });
  }
  add('chain_continuous_rear_to_front',chains.length,{candidates:chains.length,minimumStrokePx:2,rearHub:a.center,frontHub:hub||null});
  const linked=chains.filter(s=>{
    const dashes=(s.dashArray?.match(/[\d.]+/g)||[]).map(Number);
    return dashes.length>=2 && dashes.every(x=>x>=1.5 && x<=r*.16) && s.length/dashes.reduce((x,y)=>x+y,0)>=16;
  });
  add('chain_has_visible_link_pattern',linked.length,{linkPatternCandidates:linked.length,minimumRepeats:16});
  const persistent=chains.filter(s=>frames.every(f=>f[s.id] && strokeVisible(f[s.id]) && f[s.id].exposed>.025));
  add('chain_visible_across_cycle',persistent.length,{persistentCandidates:persistent.length,sampledFrames:frames.length});
  if(footPair) {
    const pedals=first.filter(s=>s.tag==='rect' && width(s)>r*.15 && width(s)<r*.6 && height(s)<r*.15 && s.exposed>.015).map(orbit).filter(o=>o && o.radius>r*.25 && o.radius<r*.8 && o.variance<.12 && Math.abs(o.turn)>5 && dist(o.center,hub)<r*.3);
    const footPedal=footPair.map(f=>Math.min(...pedals.map(p=>Math.max(...f.points.map((v,i)=>dist(v,p.points[i]))))));
    add('feet_follow_pedals',footPedal.every(d=>d<r*.3),{maxDistance:footPedal.map(short),limit:short(r*.3),pedals:pedals.length});
    const legs=first.filter(s=>s.tag==='path' && warm(s.stroke) && strokeVisible(s) && s.strokeWidth>3 && s.box[1]<hub[1]-r && s.box[3]>hub[1]-r && s.exposed>.01 && validTrack(s.id));
    const errors=footPair.map(f=>Math.min(...legs.map(s=>Math.max(...f.points.map((p,i)=>dist(p,frames[i][s.id].points.at(-1)))))));
    add('legs_follow_feet',errors.every(d=>d<r*.35),{maxDistance:errors.map(short),limit:short(r*.35),legs:legs.length});
    const arms=first.filter(s=>s.tag==='path' && validTrack(s.id) && width(s)<r*1.3 && height(s)<r*1.3 && near(s,hub)<r*.3 && s.exposed>.01);
    const armErrors=footPair.map(f=>Math.min(...arms.map(s=>Math.max(...f.points.map((p,i)=>{const pts=frames[i][s.id].points;const tip=pts.reduce((best,q)=>dist(q,hub)>dist(best,hub)?q:best,pts[0]);return dist(p,tip);})))));
    add('cranks_follow_feet',armErrors.every(d=>d<r*.4),{maxDistance:armErrors.map(short),limit:short(r*.4)});
  } else {
    for(const id of ['feet_follow_pedals','legs_follow_feet','cranks_follow_feet']) add(id,false,'no measurable foot pair');
  }
  for(const [label,wheel] of [['rear',a],['front',b]]) {
    const spokes=first.filter(s=>s.tag==='path' && strokeVisible(s) && near(s,wheel.center)<r*.2 && Math.max(...s.points.map(p=>dist(p,wheel.center)))>r*.7 && Math.max(...s.points.map(p=>dist(p,wheel.center)))<r*1.15 && s.exposed>.015 && validTrack(s.id));
    const moving=spokes.filter(s=>{
      const far=s.points.reduce((best,p,i)=>dist(p,wheel.center)>dist(s.points[best],wheel.center)?i:best,0);
      const pts=tracks(s.id).map(v=>v.points[far]);
      const radii=pts.map(p=>dist(p,wheel.center));
      return Math.max(...pts.map(p=>dist(p,s.points[far])))>r*.5 && Math.max(...radii)-Math.min(...radii)<r*.15;
    });
    add(label+'_spokes_rotate',moving.length,{visibleSpokes:spokes.length,moving:moving.length});
  }
  const bouncing=bodies.filter(s=>validTrack(s.id) && Math.max(...tracks(s.id).map(x=>x.center[1]))-Math.min(...tracks(s.id).map(x=>x.center[1]))>1.5);
  add('body_bobs',bouncing.length,{movingWhiteParts:bouncing.length});
  const backgrounds=first.filter(s=>width(s)>100 && s.center[1]<axle && validTrack(s.id) && s.exposed>.015).filter(s=>{const t=tracks(s.id);return t[4].center[0]<t[0].center[0]-2 && Math.abs(t[4].center[1]-t[0].center[1])<2;});
  add('background_scrolls_left',backgrounds.length>=3,{movingShapes:backgrounds.length});
  return {checks,chainIDs:chains.map(s=>s.id)};
}

export function imageFeatures(png) {
  const features=[],cols=12,rows=9;
  for(let y=0;y<rows;y++) for(let x=0;x<cols;x++){
    let n=0; const sum=[0,0,0];
    for(let py=Math.floor(y*png.height/rows);py<(y+1)*png.height/rows;py+=3) for(let px=Math.floor(x*png.width/cols);px<(x+1)*png.width/cols;px+=3){const i=(py*png.width+px)*4,alpha=png.data[i+3]/255;n++;for(let c=0;c<3;c++)sum[c]+=png.data[i+c]*alpha+255*(1-alpha);}
    features.push(...sum.map(v=>v/n/255));
  }
  return features;
}

export function chainPixelEvidence(before,after,probes) {
  const deltas=[];
  for(const [px,py] of probes){
    const x=Math.round(px),y=Math.round(py);
    if(x<2||y<2||x>=before.width-2||y>=before.height-2)continue;
    let best=0;
    for(let dy=-1;dy<=1;dy++)for(let dx=-1;dx<=1;dx++){
      const i=((y+dy)*before.width+x+dx)*4;
      best=Math.max(best,dist([before.data[i],before.data[i+1]],[after.data[i],after.data[i+1]])+Math.abs(before.data[i+2]-after.data[i+2]));
    }
    deltas.push(best);
  }
  return {visibleFraction:short(deltas.filter(d=>d>36).length/Math.max(1,deltas.length)),meanContrast:short(mean(deltas)),samples:deltas.length};
}
