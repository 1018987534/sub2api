// Runs only as trusted measurement code in a script-disabled offline frame.
// No element ID, title, description or model-written label earns a pass.
export function prepareSVG(source) {
  if (new TextEncoder().encode(source).length > 256 * 1024) throw Error('SVG_BYTES_LIMIT');
  if (/<!DOCTYPE|<!ENTITY|<\?/i.test(source)) throw Error('SVG_DECLARATION_FORBIDDEN');
  const doc = new DOMParser().parseFromString(source, 'image/svg+xml');
  if (doc.querySelector('parsererror') || doc.documentElement.localName !== 'svg') throw Error('SVG_XML_INVALID');
  const root = doc.documentElement;
  const ns = 'http://www.w3.org/2000/svg';
  const tags = new Set('svg g defs path circle ellipse line polyline polygon rect linearGradient radialGradient stop clipPath filter feGaussianBlur title desc animate animateTransform animateMotion'.split(' '));
  const animated = new Set(['d', 'transform', 'opacity', 'stroke-dashoffset', 'cx', 'cy', 'x', 'y', 'r']);
  const styles = new Set('fill stroke stroke-width stroke-linecap stroke-linejoin fill-opacity stroke-opacity opacity fill-rule display visibility'.split(' '));
  const ids = new Map(), timings = [];
  let count = 0;
  function visit(el, depth) {
    if (++count > 6000 || depth > 48) throw Error('SVG_COMPLEXITY_LIMIT');
    if (el.namespaceURI !== ns) throw Error('SVG_NAMESPACE_FORBIDDEN');
    if (!tags.has(el.localName)) throw Error((['script','foreignObject','image','style','a','iframe'].includes(el.localName)?'SVG_ELEMENT_FORBIDDEN:':'SVG_ELEMENT_UNSUPPORTED:') + el.localName);
    if (el.localName === 'feGaussianBlur') {
      const values=(el.getAttribute('stdDeviation')||'0').split(/[ ,]+/).map(Number);
      if(!values.every(x=>Number.isFinite(x)&&x>=0&&x<=12))throw Error('SVG_FILTER_LIMIT_UNSUPPORTED');
    }
    if (el !== root && el.localName === 'svg') throw Error('SVG_NESTED_VIEWPORT_UNSUPPORTED');
    if (el.id) {
      if (ids.has(el.id)) throw Error('SVG_DUPLICATE_ID');
      ids.set(el.id, el);
    }
    for (const a of el.attributes) {
      if (/^on/i.test(a.localName) || /(?:https?|file|data|javascript):/i.test(a.value) && !a.name.startsWith('xmlns')) throw Error('SVG_EXTERNAL_OR_ACTIVE_ATTRIBUTE');
      if (a.localName === 'href' && !/^#[A-Za-z_][\w:.-]*$/.test(a.value)) throw Error('SVG_EXTERNAL_REFERENCE');
      if (/url\s*\(/i.test(a.value) && !/^url\(#[A-Za-z_][\w:.-]*\)$/.test(a.value.trim())) throw Error('SVG_EXTERNAL_PAINT');
      if (a.name === 'style') {
        for (const part of a.value.split(';').filter(s => s.trim())) {
          const at = part.indexOf(':');
          if (at < 0 || !styles.has(part.slice(0, at).trim()) || /[{}@\\]|expression|!important/i.test(part)) throw Error('SVG_STYLE_UNSUPPORTED');
        }
      }
      if (a.value.length > 65536) throw Error('SVG_ATTRIBUTE_LIMIT');
    }
    if (el.localName.startsWith('animate')) {
      const attr = el.getAttribute('attributeName');
      if (el.localName !== 'animateMotion' && !animated.has(attr)) throw Error('SVG_ANIMATION_ATTRIBUTE_FORBIDDEN');
      const dur = el.getAttribute('dur') || '';
      const m = dur.match(/^([0-9]*\.?[0-9]+)(ms|s)$/);
      const seconds = m ? Number(m[1]) / (m[2] === 'ms' ? 1000 : 1) : NaN;
      if (!(seconds >= .1 && seconds <= 60)) throw Error('SVG_ANIMATION_DURATION_UNSUPPORTED');
      if (el.hasAttribute('begin')) {
        const begin=el.getAttribute('begin');
        if(!/^-?(?:\d*\.)?\d+(?:s|ms)?$/.test(begin)||Math.abs(parseFloat(begin))>60)throw Error('SVG_ANIMATION_BEGIN_UNSUPPORTED');
      }
      timings.push({ seconds, repeat: el.getAttribute('repeatCount'), kind: el.localName, type: el.getAttribute('type'), attr });
    }
    for (const child of el.children) visit(child, depth + 1);
  }
  // use is handled separately, after all references have been resolved.
  tags.add('use');
  visit(root, 0);
  const view = (root.getAttribute('viewBox') || '').trim().split(/[ ,]+/).map(Number);
  if (Number(root.getAttribute('width')) !== 1200 || Number(root.getAttribute('height')) !== 900 || view.join(',') !== '0,0,1200,900') throw Error('SVG_CANVAS_EXPECTED_1200x900');
  for (const el of root.querySelectorAll('*')) {
    for (const a of el.attributes) {
      const ref = a.localName === 'href' ? a.value.slice(1) : a.value.match(/^url\(#([^)]*)\)$/)?.[1];
      if (ref && !ids.has(ref)) throw Error('SVG_REFERENCE_MISSING');
    }
  }
  let expanded = 0;
  function expand(el, stack = []) {
    if (++expanded > 9000) throw Error('SVG_EXPANSION_LIMIT');
    if (el.localName === 'use') {
      const href = el.getAttribute('href') || el.getAttributeNS('http://www.w3.org/1999/xlink', 'href');
      const name = href?.slice(1);
      if (!name || !ids.has(name) || stack.includes(name) || stack.length > 20) throw Error('SVG_REFERENCE_CYCLE_OR_MISSING');
      const ref = ids.get(name);
      if (!['g', 'path', 'circle', 'ellipse', 'line', 'rect', 'polygon', 'polyline'].includes(ref.localName)) throw Error('SVG_USE_TARGET_UNSUPPORTED');
      const wrapper = doc.createElementNS(ns, 'g');
      for (const a of el.attributes) if (!['href', 'id', 'x', 'y', 'width', 'height'].includes(a.localName)) wrapper.setAttribute(a.name, a.value);
      for (const child of el.children) {
        if (!child.localName.startsWith('animate')) throw Error('SVG_USE_CHILD_UNSUPPORTED');
        wrapper.append(child.cloneNode(true));
      }
      const offset = doc.createElementNS(ns, 'g');
      offset.setAttribute('transform', `translate(${Number(el.getAttribute('x') || 0)} ${Number(el.getAttribute('y') || 0)})`);
      offset.append(ref.cloneNode(true)); wrapper.append(offset); el.replaceWith(wrapper);
      expand(wrapper, [...stack, name]);
      return;
    }
    for (const c of [...el.children]) expand(c, stack);
  }
  expand(root);
  // Expanded geometry needs no source IDs; retain only paint/clip definitions.
  for (const el of root.querySelectorAll('[id]')) if (!['linearGradient', 'radialGradient', 'clipPath'].includes(el.localName)) el.removeAttribute('id');
  return { svg: new XMLSerializer().serializeToString(root), timings, sourceNodes: count, expandedNodes: expanded };
}

export function measureScene(time) {
  const svg = document.querySelector('svg');
  svg.pauseAnimations(); svg.setCurrentTime(time);
  const shapes = [...svg.querySelectorAll('path,circle,ellipse,line,polyline,polygon,rect')].filter(e => !e.closest('defs,clipPath'));
  function paint(value) {
    const m = value.match(/url\(.*?#([^)'"]+)/);
    if (!m) return value;
    const grad = document.getElementById(m[1]);
    const stops = grad ? [...grad.querySelectorAll('stop')] : [];
    return stops.length ? getComputedStyle(stops[Math.floor(stops.length / 2)]).stopColor : 'none';
  }
  return shapes.map((el, id) => {
    const cs = getComputedStyle(el);
    let opacity = 1, visible = true;
    for (let a = el; a && a !== svg.parentNode; a = a.parentElement) {
      const s = getComputedStyle(a); opacity *= Number(s.opacity);
      if (s.display === 'none' || s.visibility === 'hidden' || s.visibility === 'collapse') visible = false;
    }
    if (!visible || opacity < .08) return null;
    const matrix = el.getCTM();
    if (!matrix || !Number.isFinite(matrix.a) || Math.abs(matrix.a * matrix.d - matrix.b * matrix.c) < .00001) return null;
    let bb; try { bb = el.getBBox(); } catch { return null; }
    const transform = p => { const q = new DOMPoint(p.x, p.y).matrixTransform(matrix); return [q.x, q.y]; };
    const corners = [[bb.x, bb.y], [bb.x + bb.width, bb.y], [bb.x, bb.y + bb.height], [bb.x + bb.width, bb.y + bb.height]].map(([x,y]) => transform({x,y}));
    const box = [Math.min(...corners.map(p=>p[0])), Math.min(...corners.map(p=>p[1])), Math.max(...corners.map(p=>p[0])), Math.max(...corners.map(p=>p[1]))];
    if (box[2] < 0 || box[0] > 1200 || box[3] < 0 || box[1] > 900) return null;
    const points = []; let length = 0;
    try {
      length = el.getTotalLength();
      for (let i = 0; i <= 48; i++) points.push(transform(el.getPointAtLength(length * i / 48)));
    } catch { return null; }
    // Hit testing prevents covered, transparent or off-canvas decoy parts earning credit.
    let hits = 0, trials = 0;
    const test = p => {
      if (p[0] >= 0 && p[0] < 1200 && p[1] >= 0 && p[1] < 900) { trials++; if (document.elementFromPoint(p[0],p[1]) === el) hits++; }
    };
    for (let i=0;i<points.length;i+=2) test(points[i]);
    for (let y=1;y<4;y++) for (let x=1;x<4;x++) test([box[0]+(box[2]-box[0])*x/4,box[1]+(box[3]-box[1])*y/4]);
    const center = [(box[0]+box[2])/2,(box[1]+box[3])/2];
    const radius = el.localName === 'circle' ? el.r.animVal.value * Math.hypot(matrix.a,matrix.b) : null;
    return { id, tag: el.localName, box, center, radius, points, length, exposed: trials ? hits/trials : 0, opacity, fillOpacity: Number(cs.fillOpacity), strokeOpacity: Number(cs.strokeOpacity), fill: paint(cs.fill), stroke: paint(cs.stroke), strokeWidth: parseFloat(cs.strokeWidth) * Math.hypot(matrix.a,matrix.b), dashArray: cs.strokeDasharray, closed: el.localName !== 'path' || /z/i.test(el.getAttribute('d') || '') };
  });
}

// This is pixel evidence, not source-code evidence. Exact point probes are
// compared with a second rendering that removes just the candidate chain.
export function chainPixelProbes(ids) {
  const svg = document.querySelector('svg');
  const shapes = [...svg.querySelectorAll('path,circle,ellipse,line,polyline,polygon,rect')].filter(e => !e.closest('defs,clipPath'));
  const probes = [];
  for (const id of ids) {
    const el = shapes[id], matrix = el?.getCTM();
    if (!matrix) continue;
    const length = el.getTotalLength();
    for (let i = 0; i < 128; i++) {
      const q = el.getPointAtLength(length * (i + .5) / 128);
      const p = new DOMPoint(q.x,q.y).matrixTransform(matrix);
      probes.push([p.x,p.y]);
    }
  }
  return probes;
}

export function hideShapes(ids) {
  const svg = document.querySelector('svg');
  const shapes = [...svg.querySelectorAll('path,circle,ellipse,line,polyline,polygon,rect')].filter(e => !e.closest('defs,clipPath'));
  for (const id of ids) shapes[id]?.style.setProperty('display','none');
}
