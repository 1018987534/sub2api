"""Explain abnormal supplier models using saved prices, not guessed bill joins."""
from collections import Counter, defaultdict
from datetime import datetime
from decimal import Decimal
import gzip
import hashlib
import json
from pathlib import Path

ZERO=Decimal(0)
MILLION=Decimal(1000000)
PARTS=(('输入','input_tokens','input_cost'),('输出','output_tokens','output_cost'),
       ('缓存读','cache_read_tokens','cache_read_cost'),('缓存写','cache_creation_tokens','cache_creation_cost'))
INVARIANTS='id account_id group_id model input_tokens output_tokens cache_read_tokens cache_creation_tokens total_cost actual_cost rate_multiplier created_at'.split()


def dec(value):
    return Decimal(str(value or 0))


def encode(value):
    return json.dumps(value,ensure_ascii=False,sort_keys=True,separators=(',',':'),default=str)


def stamp(value):
    return datetime.fromisoformat(value.replace('Z','+00:00'))


def validate_components(current,context):
    if any(current[k]!=context.get(k) for k in ('date','start','end')) or context.get('coverage',{}).get('sql_read_only')!='on':
        raise ValueError('Price-component window/read-only provenance mismatch')
    saved={row['id']:row for row in current['usage']}
    rows=context.get('usage_price_components',[])
    if len(rows)!=len(saved) or {r['id'] for r in rows}!=set(saved):
        raise ValueError('Price-component IDs differ from original snapshot')
    for row in rows:
        original=saved[row['id']]
        for field in INVARIANTS:
            a,b=original.get(field),row.get(field)
            if field=='created_at':equal=stamp(a)==stamp(b)
            elif field in ('model',):equal=a==b
            else:equal=dec(a)==dec(b) if a is not None and b is not None else a==b
            if not equal:raise ValueError('Persisted price components changed original '+field)
    return {r['id']:r for r in rows}


def load_components(current,output,fetch=None):
    """Retain the original snapshot; supplement only independently invariant rows."""
    fingerprint=hashlib.sha256(encode(current['usage']).encode()).hexdigest()
    path=Path(output)/'local-price-components.json.gz'
    if path.is_file():
        context=json.loads(gzip.decompress(path.read_bytes()))
        if context.get('snapshot_usage_sha256')==fingerprint:
            return validate_components(current,context),{'status':'verified','source':'persisted_usage_logs',
                'evidence':str(path),'snapshot_usage_sha256':fingerprint,'rows':len(current['usage'])}
    if all(all(r.get(cost) is not None for _,_,cost in PARTS) for r in current['usage']):
        return {r['id']:r for r in current['usage']},{'status':'verified','source':'original_snapshot_components'}
    if fetch is None:return {},{'status':'unverified','reason':'original_snapshot_has_no_price_components_offline'}
    context=fetch();rows=validate_components(current,context)
    context['snapshot_usage_sha256']=fingerprint
    temp=path.with_suffix('.next');temp.write_bytes(gzip.compress(encode(context).encode(),mtime=0));temp.replace(path)
    return rows,{'status':'verified','source':'persisted_usage_logs','evidence':str(path),
        'snapshot_usage_sha256':fingerprint,'rows':len(rows)}


def unit_points(rows,*,consistent_only=False):
    result=[]
    for label,tokens,cost in PARTS:
        counts=Counter()
        for row in rows:
            if row.get('billing_mode') not in (None,'','token'):continue
            if not dec(row.get(tokens)) or row.get(cost) is None:continue
            if consistent_only:
                if any(row.get(c) is None for _,_,c in PARTS):continue
                if abs(sum((dec(row[c]) for _,_,c in PARTS),ZERO)-dec(row.get('total_cost'))) > Decimal('0.00000002'):continue
            unit=(dec(row[cost])*MILLION/dec(row[tokens])).quantize(Decimal('0.000001'))
            rate=dec(row.get('rate_multiplier',1))
            counts[(unit,rate,unit*rate)]+=1
        for (unit,rate,effective),n in sorted(counts.items()):
            result.append({'component':label,'token_field':tokens,'base_per_million':str(unit),
                'rate_multiplier':str(rate),'effective_per_million':str(effective),'observed_rows':n})
    return result


def safe_sample(row):
    fields='id request_id created_at model requested_model upstream_model upstream_response_model upstream_model_mismatch model_mapping_chain group_id input_tokens output_tokens cache_read_tokens cache_creation_tokens input_cost output_cost cache_read_cost cache_creation_cost total_cost actual_cost rate_multiplier'.split()
    return {k:row.get(k) for k in fields}


def build(result,current,bills,components,proof):
    groups={g['id']:g for g in current.get('groups',[])}
    counts=proof.get('count_checks',[])
    by_id={r['id']:{**r,**components.get(r['id'],{})} for r in current['usage']}
    output=[]
    for supplier in result['conclusions']['abnormal']:
        models=sorted({r['model'] for r in supplier.get('reviews',[])} | {r['model'] for r in supplier.get('models',[])})
        sources=[p for p in bills['providers'] if str(p.get('supplier_id'))==str(supplier['supplier_id'])]
        for model in models:
            reviews=[r for r in supplier['reviews'] if r['model']==model]
            financial=[r for r in supplier.get('models',[]) if r['model']==model]
            selected_keys={(r['origin'],r.get('key_id')) for r in reviews if r.get('origin')}
            issue_ids={r.get('bill_id') for r in reviews}|{r.get('sample',{}).get('bill_id') for r in supplier.get('models',[]) if r['model']==model}
            for p in sources:
                selected_keys.update((p['origin'],r.get('api_key_id')) for r in p.get('rows',[]) if r.get('id') in issue_ids)
            selected_counts=[c for c in counts if (c['origin'],c['key_id']) in selected_keys]
            accounts={aid for c in selected_counts for aid in c['production_accounts']}
            upstream=[r for p in sources for r in p.get('rows',[]) if (p['origin'],r.get('api_key_id')) in selected_keys and r.get('model')==model]
            local=[]
            for row in by_id.values():
                if row.get('account_id') not in accounts:continue
                model_names={row.get('model'),row.get('requested_model'),row.get('upstream_model')}
                if row.get('upstream_model_mismatch') is True:model_names.add(row.get('upstream_response_model'))
                if model not in model_names:continue
                windows=[c for c in selected_counts if row['account_id'] in c['production_accounts']]
                if not any(stamp(c.get('alignment_start',current['start']))<=stamp(row['created_at'])<stamp(c.get('alignment_end',current['end'])) for c in windows):continue
                local.append(row)
            local_groups=[]
            for gid in sorted({r.get('group_id') for r in local},key=str):
                rows=[r for r in local if r.get('group_id')==gid]
                local_groups.append({'group_id':gid,'group':groups.get(gid,{}).get('name'),
                    'rows':len(rows),'base_total':str(sum((dec(r.get('total_cost')) for r in rows),ZERO)),
                    'customer_charged':str(sum((dec(r.get('actual_cost')) for r in rows),ZERO)),
                    'unit_prices':unit_points(rows,consistent_only=True),'currency':'site_coins',
                    'evidence':'persisted_per_request_cost_components_not_current_configuration'})
            residual={}
            for r in reviews:
                if r.get('direction')=='local_only':continue
                for bill in r.get('bills',[]):residual[(r.get('origin'),bill['id'])]=bill
            residual_rows=list(residual.values())
            paid=[r for r in residual_rows if dec(r.get('actual_cost'))!=0]
            sample=next((r for r in upstream if r['id'] in issue_ids and any(x['code']=='COMPONENT_SUM_MISMATCH' for x in reviews)),None)
            paid_ids={r['id'] for r in paid}
            sample=sample or next((r for r in upstream if r['id'] in paid_ids),None) or next((r for r in upstream if dec(r.get('actual_cost'))!=0),None)
            comparison=None
            if sample:
                signature=lambda r:tuple(int(r.get(k) or 0) for _,k,_ in PARTS)
                candidates=[r for r in local if signature(r)==signature(sample)]
                # This display is deliberately NOT a new request join.
                if candidates:
                    comparison={'upstream':safe_sample(sample),'local':safe_sample(candidates[0]),
                        'association':'same_metering_example_not_exact_request_match','candidate_rows':len(candidates),
                        'warning':'两站请求号未连通；仅比较同计量算式，不认定同一请求或实际利润。'}
            causes=[]
            if any(r['code']=='INPUT_CACHE_REDISTRIBUTION' for r in reviews):
                causes.append({'kind':'input_cache_redistribution_risk','certainty':'see_per_risk_association',
                    'text':'输入/缓存分类变化会改变计费，不是单纯数量误差；即使双方各自算式正确或数量残差≤20也单列风险。候选不是精确同笔，未确认亏损或退款。'})
            for finding in financial:
                causes.append({'kind':'billing_formula_difference','certainty':'bill_formula' if finding['code']=='MULTIPLIER_MISMATCH' else 'historical_policy_verified' if finding.get('policy_verified') else 'historical_policy_unverified',
                    'text':f'账单实收{finding["charged"]}，复算{finding["expected"]}，差额{finding["difference"]}（{finding["currency"]}）；'+
                        ('只相对于账单所载倍率公式，不自动产生补款或退款。' if finding['code']=='MULTIPLIER_MISMATCH' else '免费政策历史适用未核实时仅属疑似。')})
            if any(r['code']=='COMPONENT_SUM_MISMATCH' for r in reviews):
                causes.append({'kind':'component_field_inconsistency','certainty':'observed',
                    'text':'上游费用分项加总与账单基础费不相等，但基础费×所载倍率与实收相等；这是分项/总额口径冲突，不是已确认多扣。'})
                if comparison:
                    up,lo=comparison['upstream'],comparison['local']
                    def component_sum(r):
                        return sum((dec(r[cost]) for _,_,cost in PARTS),ZERO) if all(r.get(cost) is not None for _,_,cost in PARTS) else None
                    ups,los=component_sum(up),component_sum(lo)
                    if los is not None and abs(los-dec(lo['total_cost']))>Decimal('0.00000002'):
                        causes.append({'kind':'both_sides_component_gap','certainty':'observed_separate_records_not_exact_join',
                            'text':f'本站同计量示例也存在分项/总额冲突：分项合计{los}、基础总费{lo["total_cost"]}；上游分项合计{ups}、基础总费{up["total_cost"]}。不能只归咎上游；具体分项生成/保存原因尚未证实，也未确认程序Bug。'})
                    prices=defaultdict(set)
                    for point in unit_points(local,consistent_only=True):prices[point['token_field']].add(dec(point['base_per_million']))
                    if all(not dec(up.get(tokens)) or len(prices[tokens])==1 for _,tokens,_ in PARTS):
                        calculation=[]
                        for label,tokens,cost in PARTS:
                            amount=dec(up.get(tokens));unit=next(iter(prices[tokens])) if amount else ZERO
                            calculation.append({'component':label,'tokens':str(amount),'base_per_million':str(unit),
                                'base_cost':str(amount*unit/MILLION)})
                        subtotal=sum((dec(x['base_cost']) for x in calculation),ZERO)
                        if subtotal==dec(up['total_cost'])==dec(lo['total_cost']):
                            comparison['reconstruction']={'basis':'same_model_other_consistent_saved_local_rows_not_exact_request_attribution',
                                'components':calculation,'base_total':str(subtotal),
                                'upstream_total_by_recorded_rate':str(subtotal*dec(up['rate_multiplier'])),
                                'local_total_by_recorded_rate':str(subtotal*dec(lo['rate_multiplier']))}
                            causes.append({'kind':'total_reconstructs_but_component_fields_conflict','certainty':'arithmetic_from_observed_price_points',
                                'text':f'用同型号其它分项完整记录的基础单价复算，Token费用合计{subtotal}，恰等于两侧总费；再各乘上游{up["rate_multiplier"]}及本站{lo["rate_multiplier"]}可得到两侧实扣。异常在分项字段口径，不是已确认总额或倍率多扣。'})
                    if dec(up['total_cost'])==dec(lo['total_cost']) and all(r.get('input_cost') is not None for r in (up,lo)) and dec(up['input_cost'])<dec(lo['input_cost']):
                        causes.append({'kind':'same_metering_base_agrees','certainty':'observed_comparison_not_exact_join',
                            'text':'相同计量示例的本站基础费与上游总额一致；上游输入分项低于本站已存输入分项。更像分项漏拆或导出字段问题，具体上游实现尚未确认。'})
                        if all(up.get(cost) is not None for _,_,cost in PARTS):
                            implied=dec(up['total_cost'])-sum((dec(up[cost]) for _,_,cost in PARTS if cost!='input_cost'),ZERO)
                            causes.append({'kind':'input_component_remainder','certainty':'algebraic_remainder_not_a_modified_invoice',
                                'text':f'若保持输出/缓存分项不变，要与总额相加一致，输入分项需为{implied}，而原字段为{up["input_cost"]}；仅说明字段冲突，不改写原账单。'})
            if residual_rows:
                causes.append({'kind':'quantity_not_price','certainty':'observed',
                    'text':f'这是{len(residual_rows)}条计量残差，不是{len(residual_rows)}条收费：{len(residual_rows)-len(paid)}条费用为0，{len(paid)}条非零费用合计{sum((dec(r["actual_cost"]) for r in paid),ZERO)}；没有精确跨站标识，不能认定多扣。'})
            if any(r.get('direction')=='local_only' for r in reviews):
                causes.append({'kind':'local_only_metering','certainty':'observed',
                    'text':'本站有计量、上游缺对应计量；上游实收未知，不推断少扣或应补款。'})
            cause_counts=Counter()
            paid_ids={r['id'] for r in paid}
            charge_cause_split={'zero_charge':Counter(),'nonzero_charge':Counter()}
            for r in reviews:
                cause_counts.update(r.get('root_cause_analysis',{}).get('categories',{}))
                for evidence in r.get('root_cause_analysis',{}).get('rows',[]):
                    charge_cause_split['nonzero_charge' if evidence.get('bill_id') in paid_ids else 'zero_charge'][evidence.get('category','unexplained')]+=1
            if cause_counts:
                causes.append({'kind':'contextual_candidates','certainty':'context_only_not_exact_attribution',
                    'categories':dict(cause_counts),'text':'错误重试、后台恢复及有界时段候选仅解释可能来源，不建立逐笔账单归属。'})
            if local and upstream:
                causes.append({'kind':'different_customer_and_supplier_multiplier','certainty':'persisted_billing_values',
                    'upstream_rates':sorted({str(r.get('rate_multiplier')) for r in upstream}),
                    'local_rates':sorted({str(r.get('rate_multiplier')) for r in local}),
                    'text':'上游成本倍率与本站客户收费倍率本来不同；按各自单价和倍率计算，不把两侧总费用相减当核账差额。'})
            output.append({'supplier':supplier['name'],'supplier_id':supplier['supplier_id'],'model':model,
                'issue_codes':sorted({r['code'] for r in reviews}),
                'upstream':{'rows':len(upstream),'unit_prices':unit_points(upstream,consistent_only=True),
                    'currency':sources[0].get('currency','supplier_credits') if sources else 'supplier_credits',
                    'charged':str(sum((dec(r.get('actual_cost')) for r in upstream),ZERO)),
                    'price_source':'consistent_saved_bill_components;not_a_current_catalog_or_independent_balance_debit'},
                'local':local_groups,'sample':comparison,'upstream_sample':safe_sample(sample) if sample else None,
                'local_sample':safe_sample(local[0]) if local else None,
                'local_price_coverage':'saved_successful_usage_components' if local_groups else 'no_successful_local_usage_price_evidence_for_model_in_window',
                'quantity_residual':{'rows':len(residual_rows),'zero_charge_rows':len(residual_rows)-len(paid),
                    'nonzero_charge_rows':len(paid),'charged':str(sum((dec(r.get('actual_cost')) for r in paid),ZERO)),
                    'causal_context_by_charge':{k:dict(v) for k,v in charge_cause_split.items()},
                    'nonzero_samples':[safe_sample(next((u for u in upstream if u['id']==r['id']),r)) for r in paid[:2]],'exact_request_attribution':False},
                'root_causes':causes,'financial_formula_findings':financial,
                'confirmed_overcharge':any(x.get('direction')=='overcharge' and (x['code']=='MULTIPLIER_MISMATCH' or x.get('policy_verified')) for x in financial),
                'confirmed_undercharge':any(x.get('direction')=='undercharge' and x['code']=='MULTIPLIER_MISMATCH' for x in financial),
                'limitations':['单价单位为各自记账单位/百万Token；上游积分与本站coins不自动换汇。',
                    '单价来自请求已存分项，不以当前配置冒充历史价格；零Token项无观察单价。',
                    '相同Token计量不是精确请求匹配；没有独立余额扣费链不宣称资金流核平。']})
    return output


def render(items,table,esc):
    html='<section id="model-price-comparison"><h2>异常模型：上游定价、本站定价与差别根因</h2><p>单价均为每百万Token，各用各自记账单位；不是当前配置价，不自动跨币种换算。</p>'
    for item in items:
        html+='<h3>'+esc(item['supplier']+' · '+item['model'])+'</h3>'
        rows=[]
        for side,values in [('上游',item['upstream']['unit_prices'])]+[(f'本站 {g["group"]}（{g["group_id"]}）',g['unit_prices']) for g in item['local']]:
            for p in values:
                rows.append({'侧别':side,'项目':p['component'],'基础单价':p['base_per_million'],
                    '倍率':p['rate_multiplier'],'上游折后单价 / 本站客户单价':p['effective_per_million']})
        html+=table(rows) if rows else '<p>历史单价证据不足，不猜价格。</p>'
        if not item['local']:html+='<p>本站该来源/型号在可查窗口内没有成功用量定价证据；历史客户单价未核实，不能用当前配置补造。</p>'
        residual=item['quantity_residual']
        if residual['rows']:
            html+='<p><strong>数量差异不是价格错误：</strong>'+str(residual['rows'])+'条残差，其中'+str(residual['zero_charge_rows'])+'条费用为0，只有'+str(residual['nonzero_charge_rows'])+'条非零，合计'+esc(residual['charged'])+'上游积分；不等于已确认多扣。</p>'
            paid_causes=residual['causal_context_by_charge']['nonzero_charge']
            if paid_causes:
                labels={'error_or_retry_candidate':'报错/重试时段候选','background_activity_candidate':'后台恢复候选','unexplained':'仍无因果线索','exact_failed_attempt':'明确请求号关联失败尝试'}
                html+='<p>非零收费的线索分解：'+esc('；'.join(labels.get(k,k)+str(v)+'条' for k,v in paid_causes.items()))+'。除明确请求号关联外，候选不等于精确账单归属。</p>'
        for c in item['root_causes']:html+='<p><strong>差别根因：</strong>'+esc(c['text'])+'</p>'
        sample=item['sample']
        if sample:
            html+='<p><strong>同计量算式示例（不是精确跨站匹配）：</strong>'+esc(sample['warning'])+'</p>'
            rows=[]
            for name,r in [('上游账单',sample['upstream']),('本站记录',sample['local'])]:
                for label,tokens,cost in PARTS:
                    value=r.get(cost)
                    rows.append({'侧别':name+' #'+str(r['id']),'项目':label,'Token':r.get(tokens),
                        '基础费':value if value is not None else '未保存','倍率':r.get('rate_multiplier'),
                        '折后费用':str(dec(value)*dec(r.get('rate_multiplier'))) if value is not None else '未知'})
            html+=table(rows)
            html+='<p>上游实收'+esc(str(sample['upstream']['actual_cost']))+'积分；本站实收'+esc(str(sample['local']['actual_cost']))+'coins。两侧基础合计分别为'+esc(str(sample['upstream']['total_cost']))+'与'+esc(str(sample['local']['total_cost']))+'。</p>'
            if sample.get('reconstruction'):
                c=sample['reconstruction']
                html+='<p><strong>用已观察基础单价复算（不改原账单）：</strong>'+esc('＋'.join(x['tokens']+'×'+x['base_per_million']+'/1,000,000' for x in c['components'] if dec(x['tokens'])))+'＝'+esc(c['base_total'])+'；×上游倍率＝'+esc(c['upstream_total_by_recorded_rate'])+'；×本站客户倍率＝'+esc(c['local_total_by_recorded_rate'])+'。</p>'
        else:
            for r in residual['nonzero_samples'][:1]:
                html+='<p>非零代表账单#'+str(r['id'])+'，'+esc(str(r['created_at']))+'，基础费'+esc(str(r['total_cost']))+'×倍率'+esc(str(r.get('rate_multiplier')))+'＝实收'+esc(str(r['actual_cost']))+'上游积分。没有精确对应的本站请求，不能填造本站同笔费用。</p>'
                html+=table([{'项目':label,'Token':r.get(tokens),'基础费用':r.get(cost),
                    '折后费用':str(dec(r[cost])*dec(r['rate_multiplier'])) if r.get(cost) is not None and r.get('rate_multiplier') is not None else '未核实'} for label,tokens,cost in PARTS])
            lo=item.get('local_sample')
            if lo:
                html+='<p>本站独立成功示例#'+str(lo['id'])+'（不是上述上游账单的对应请求）：输入'+str(lo['input_tokens'])+'、输出'+str(lo['output_tokens'])+'、缓存读'+str(lo['cache_read_tokens'])+'；基础费'+esc(str(lo['total_cost']))+'×'+esc(str(lo['rate_multiplier']))+'＝实收'+esc(str(lo['actual_cost']))+'coins。</p>'
        html+='<p>完整价格点、样本与证据限制：<a href="pricing-comparison.json">模型定价对照JSON</a>。</p>'
    return html+'</section>'
