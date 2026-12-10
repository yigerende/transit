package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type ReportQuery struct {
	Start, End, Tab, Search, AccountID, Model, Status, Tier string
	Page, Size                                              int
	OnlyLoss                                                bool
}

// Reports read only TransitHub's local copy. Monetary arithmetic remains PostgreSQL NUMERIC.
const reportBase = `WITH client AS (
 SELECT r.*,a.name AS account_name,a.group_names,a.eligible,
 count(*) OVER (PARTITION BY r.site_id,r.key_id,r.request_id) AS client_request_count
 FROM reconciliation_records r JOIN reconciliation_sources s USING(workspace_id,source_id)
 JOIN reconciliation_accounts a ON a.workspace_id=r.workspace_id AND a.account_id=r.account_id
 WHERE r.workspace_id=$1 AND r.day BETWEEN $2::date AND $3::date AND s.side='client' AND a.eligible
), provider AS (
 SELECT r.site_id,r.key_id,r.request_id,sum(r.amount) AS actual,count(*) FILTER(WHERE r.event_type=2) AS charges,
 min(r.occurred_at) AS occurred_at,max(r.model) AS model
 FROM reconciliation_records r JOIN reconciliation_sources s USING(workspace_id,source_id)
 WHERE r.workspace_id=$1 AND r.day BETWEEN $2::date AND $3::date AND s.side='upstream'
 GROUP BY r.site_id,r.key_id,r.request_id
), joined AS (
 SELECT c.*,CASE WHEN p0.actual IS NULL AND p1.actual IS NULL THEN NULL ELSE coalesce(p0.actual,0)+coalesce(p1.actual,0) END AS upstream_amount,
 CASE WHEN c.amount IS NULL OR c.cost IS NULL THEN 'incomplete'
 WHEN c.site_id='' OR c.client_request_count<>1 OR coalesce(p0.charges,0)+coalesce(p1.charges,0)<>1 THEN 'unmatched'
 WHEN abs(c.cost-coalesce(p0.actual,0)-coalesce(p1.actual,0))>$8::numeric THEN 'different' ELSE 'matched' END AS reconciliation_status
 FROM client c
 LEFT JOIN provider p0 ON c.client_request_count=1 AND c.request_id<>'' AND p0.site_id=c.site_id AND p0.key_id=c.key_id AND p0.request_id=c.request_id
 LEFT JOIN provider p1 ON c.client_request_count=1 AND c.upstream_request_id<>'' AND c.upstream_request_id<>c.request_id AND p1.site_id=c.site_id AND p1.key_id=c.key_id AND p1.request_id=c.upstream_request_id
), filtered AS (
 SELECT * FROM joined WHERE ($4='' OR account_id=$4) AND ($5='' OR model=$5)
 AND ($6='' OR position(lower($6) in lower(account_name||' '||customer_name||' '||model||' '||request_id||' '||group_name))>0)
 AND ($7='' OR reconciliation_status=$7) AND ($9='' OR tier=$9)
)
`

func jsonValue(b []byte) any { var v any; _ = json.Unmarshal(b, &v); return v }
func (r *Repository) Report(ctx context.Context, workspace string, q ReportQuery) (map[string]any, error) {
	if _, _, err := validateDates(q.Start, q.End); err != nil {
		return nil, err
	}
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Size < 1 {
		q.Size = 30
	}
	if q.Size > 200 {
		q.Size = 200
	}
	if len(q.Search) > 200 || len(q.Model) > 200 {
		return nil, errors.New("filter too long")
	}
	var tolerance string
	if err := r.DB.QueryRow(ctx, `SELECT coalesce((SELECT settings->>'tolerance' FROM reconciliation_settings WHERE workspace_id=$1),'0.000001')`, workspace).Scan(&tolerance); err != nil {
		return nil, err
	}
	args := []any{workspace, q.Start, q.End, q.AccountID, q.Model, q.Search, q.Status, tolerance, q.Tier}
	var summary, coverage, trend []byte
	sql := reportBase + `SELECT json_build_object('requests',count(*),'revenue',sum(amount)::text,'cost',sum(cost)::text,
 'profit',CASE WHEN count(*)=count(amount) AND count(*)=count(cost) THEN sum(amount-cost)::text ELSE NULL END,
 'margin',CASE WHEN sum(amount)>0 AND count(*)=count(amount) AND count(*)=count(cost) THEN (sum(amount-cost)/sum(amount)*100)::text ELSE NULL END,
 'matched',count(*) FILTER(WHERE reconciliation_status='matched'),'different',count(*) FILTER(WHERE reconciliation_status='different'),'unmatched',count(*) FILTER(WHERE reconciliation_status='unmatched'),'incomplete',count(*) FILTER(WHERE reconciliation_status='incomplete'),
 'matchedUpstreamCost',sum(upstream_amount) FILTER(WHERE reconciliation_status IN ('matched','different'))::text) FROM filtered`
	if err := r.DB.QueryRow(ctx, sql, args...).Scan(&summary); err != nil {
		return nil, err
	}
	if err := r.DB.QueryRow(ctx, `SELECT json_build_object('tasks',count(*),'completed',count(*) FILTER(WHERE p.complete AND p.error=''),'errors',count(*) FILTER(WHERE p.error<>''),'lastSync',max(p.last_attempt_at),
 'unboundAccounts',(SELECT count(*) FROM reconciliation_accounts WHERE workspace_id=$1 AND eligible AND (binding_state<>'bound' OR binding_note<>'')),
 'accounts',(SELECT count(*) FROM reconciliation_accounts WHERE workspace_id=$1 AND eligible))
 FROM reconciliation_progress p JOIN reconciliation_sources s USING(workspace_id,source_id) WHERE p.workspace_id=$1 AND p.day BETWEEN $2::date AND $3::date AND s.active`, workspace, q.Start, q.End).Scan(&coverage); err != nil {
		return nil, err
	}
	if err := r.DB.QueryRow(ctx, reportBase+`SELECT coalesce(json_agg(t),'[]') FROM (SELECT day::text AS day,sum(amount)::text AS revenue,sum(cost)::text AS cost,CASE WHEN count(*)=count(amount) AND count(*)=count(cost) THEN sum(amount-cost)::text ELSE NULL END AS profit,count(*) AS requests FROM filtered GROUP BY day ORDER BY day)t`, args...).Scan(&trend); err != nil {
		return nil, err
	}
	result := map[string]any{"summary": jsonValue(summary), "coverage": jsonValue(coverage), "trend": jsonValue(trend), "start": q.Start, "end": q.End, "page": q.Page, "pageSize": q.Size, "basis": "account_billing_multiplier", "items": []any{}, "total": 0}
	if q.Tab == "upstreams" {
		return r.upstreamReport(ctx, workspace, q, result)
	}
	if q.Tab == "records" || q.Tab == "exceptions" {
		return r.recordReport(ctx, q, result, args)
	}
	var dimension, extra string
	switch q.Tab {
	case "models":
		dimension = "model,tier"
		extra = "model AS name,tier,'' AS id,'' AS email,'' AS groups"
	case "customers":
		dimension = "customer_id,customer_name"
		extra = "customer_name AS name,'' AS tier,customer_id AS id,customer_name AS email,'' AS groups"
	default:
		dimension = "account_id,account_name,group_names"
		extra = "account_name AS name,'' AS tier,account_id AS id,'' AS email,group_names AS groups"
	}
	aggregate := reportBase + ` , aggregated AS (SELECT ` + extra + `,count(*) AS requests,sum(input_tokens) AS input,sum(output_tokens) AS output,sum(cache_tokens) AS cache,sum(amount) AS revenue,sum(cost) AS cost,
 CASE WHEN count(*)=count(amount) AND count(*)=count(cost) THEN sum(amount-cost) ELSE NULL END AS profit,
 CASE WHEN sum(amount)>0 AND count(*)=count(amount) AND count(*)=count(cost) THEN sum(amount-cost)/sum(amount)*100 ELSE NULL END AS margin,
 count(*) FILTER(WHERE reconciliation_status='matched') AS matched,count(*) FILTER(WHERE reconciliation_status='different') AS different,count(*) FILTER(WHERE reconciliation_status='unmatched') AS unmatched,count(*) FILTER(WHERE reconciliation_status='incomplete') AS incomplete
 FROM filtered GROUP BY ` + dimension + `)`
	loss := ""
	if q.OnlyLoss {
		loss = " WHERE profit<0"
	}
	var total int64
	if err := r.DB.QueryRow(ctx, aggregate+` SELECT count(*) FROM aggregated`+loss, args...).Scan(&total); err != nil {
		return nil, err
	}
	query := aggregate + ` SELECT coalesce(json_agg(t),'[]') FROM (SELECT name,tier,id,email,groups,requests,input,output,cache,revenue::text,cost::text,profit::text,margin::text,matched,different,unmatched,incomplete FROM aggregated` + loss + ` ORDER BY revenue DESC NULLS LAST,name LIMIT $10 OFFSET $11)t`
	var rows []byte
	params := append(append([]any{}, args...), q.Size, (q.Page-1)*q.Size)
	if err := r.DB.QueryRow(ctx, query, params...).Scan(&rows); err != nil {
		return nil, err
	}
	result["items"] = jsonValue(rows)
	result["total"] = total
	return result, nil
}
func (r *Repository) recordReport(ctx context.Context, q ReportQuery, result map[string]any, args []any) (map[string]any, error) {
	evidence := reportBase + `, evidence AS (SELECT record_id AS id,occurred_at AS time,request_id AS "requestId",account_id AS "accountId",account_name AS name,customer_name AS customer,group_name AS "groupName",model,tier,amount::text AS revenue,cost::text,upstream_amount::text AS "upstreamCost",(cost-upstream_amount)::text AS difference,reconciliation_status AS status,billing_type AS "billingType",input_tokens AS input,output_tokens AS output,cache_tokens AS cache FROM filtered`
	if q.Tab == "exceptions" {
		evidence += ` WHERE reconciliation_status<>'matched'
 UNION ALL SELECT 'upstream:'||p.site_id||':'||p.key_id||':'||p.request_id,p.occurred_at,p.request_id,'',coalesce(site.name,p.site_id),'','',p.model,'',NULL,NULL,p.actual::text,NULL,'upstream_unmatched',0,0,0,0
 FROM provider p LEFT JOIN upstream_sites site ON site.id=p.site_id AND site.admin_account_id=$1
 WHERE EXISTS(SELECT 1 FROM reconciliation_accounts a WHERE a.workspace_id=$1 AND a.eligible AND a.site_id=p.site_id AND a.key_id=p.key_id AND ($4='' OR a.account_id=$4))
 AND NOT EXISTS(SELECT 1 FROM client c WHERE c.site_id=p.site_id AND c.key_id=p.key_id AND p.request_id<>'' AND (p.request_id=c.request_id OR p.request_id=c.upstream_request_id))
 AND ($5='' OR p.model=$5) AND ($6='' OR position(lower($6) in lower(p.request_id||' '||p.model||' '||coalesce(site.name,'')))>0)
 AND ($7='' OR $7='upstream_unmatched') AND $9=''`
	}
	evidence += `)`
	var total int64
	if err := r.DB.QueryRow(ctx, evidence+` SELECT count(*) FROM evidence`, args...).Scan(&total); err != nil {
		return nil, err
	}
	query := evidence + ` SELECT coalesce(json_agg(t),'[]') FROM (SELECT * FROM evidence ORDER BY time DESC,id LIMIT $10 OFFSET $11)t`
	params := append(append([]any{}, args...), q.Size, (q.Page-1)*q.Size)
	var rows []byte
	if err := r.DB.QueryRow(ctx, query, params...).Scan(&rows); err != nil {
		return nil, err
	}
	result["items"] = jsonValue(rows)
	result["total"] = total
	return result, nil
}
func (r *Repository) upstreamReport(ctx context.Context, workspace string, q ReportQuery, result map[string]any) (map[string]any, error) {
	// Summarize each site/key once even when several client accounts share it.
	query := `WITH selected AS (SELECT DISTINCT site_id,key_id FROM reconciliation_accounts WHERE workspace_id=$1 AND eligible AND binding_state='bound' AND ($4='' OR account_id=$4)),
 u AS (SELECT r.site_id,r.key_id,sum(r.amount) amount,count(*) FILTER(WHERE event_type=2) requests FROM reconciliation_records r JOIN reconciliation_sources s USING(workspace_id,source_id) JOIN selected k ON k.site_id=r.site_id AND k.key_id=r.key_id WHERE r.workspace_id=$1 AND s.side='upstream' AND r.day BETWEEN $2::date AND $3::date GROUP BY r.site_id,r.key_id),
 c AS (SELECT r.site_id,r.key_id,sum(r.cost) cost,sum(r.amount) revenue FROM reconciliation_records r JOIN reconciliation_sources s USING(workspace_id,source_id) JOIN reconciliation_accounts a ON a.workspace_id=r.workspace_id AND a.account_id=r.account_id WHERE r.workspace_id=$1 AND s.side='client' AND a.eligible AND r.day BETWEEN $2::date AND $3::date GROUP BY r.site_id,r.key_id),
 a AS (SELECT site_id,key_id,max(key_name) AS key_name,count(*) accounts FROM reconciliation_accounts WHERE workspace_id=$1 AND eligible AND binding_state='bound' GROUP BY site_id,key_id),
 coverage AS (SELECT src.site_id,src.key_id,
 bool_and(p.complete AND p.error='') AND count(*)=(count(DISTINCT src.source_id)*($3::date-$2::date+1)) AND count(DISTINCT src.side)=2 AS complete
 FROM reconciliation_sources src JOIN reconciliation_progress p USING(workspace_id,source_id)
 WHERE src.workspace_id=$1 AND src.active AND p.day BETWEEN $2::date AND $3::date GROUP BY src.site_id,src.key_id)
 SELECT coalesce(json_agg(t),'[]') FROM (SELECT k.site_id AS id,coalesce(site.name,k.site_id) AS name,site.platform,k.key_id AS "keyId",a.key_name AS "keyName",a.accounts,u.requests,
 CASE WHEN coverage.complete THEN coalesce(u.amount,0)::text ELSE u.amount::text END AS "upstreamCost",c.cost::text AS cost,c.revenue::text AS revenue,
 CASE WHEN coverage.complete THEN (coalesce(c.cost,0)-coalesce(u.amount,0))::text ELSE NULL END AS difference,
 CASE WHEN coverage.complete THEN 'success' ELSE 'running' END AS status
 FROM selected k LEFT JOIN upstream_sites site ON site.id=k.site_id AND site.admin_account_id=$1 LEFT JOIN u USING(site_id,key_id) LEFT JOIN c USING(site_id,key_id) LEFT JOIN a USING(site_id,key_id) LEFT JOIN coverage USING(site_id,key_id) ORDER BY name,k.key_id)t`
	var rows []byte
	if err := r.DB.QueryRow(ctx, query, workspace, q.Start, q.End, q.AccountID).Scan(&rows); err != nil {
		return nil, err
	}
	result["items"] = jsonValue(rows)
	result["total"] = len(result["items"].([]any))
	return result, nil
}
func (r *Repository) CSV(ctx context.Context, workspace string, q ReportQuery) ([]map[string]any, error) {
	if _, _, err := validateDates(q.Start, q.End); err != nil {
		return nil, err
	}
	var tolerance string
	if err := r.DB.QueryRow(ctx, `SELECT coalesce((SELECT settings->>'tolerance' FROM reconciliation_settings WHERE workspace_id=$1),'0.000001')`, workspace).Scan(&tolerance); err != nil {
		return nil, err
	}
	query := reportBase + `SELECT coalesce(json_agg(t),'[]') FROM (SELECT occurred_at AS time,request_id AS "requestId",account_id AS "accountId",account_name AS name,customer_name AS customer,group_name AS "groupName",model,tier,amount::text AS revenue,cost::text,upstream_amount::text AS "upstreamCost",(cost-upstream_amount)::text AS difference,reconciliation_status AS status,billing_type AS "billingType" FROM filtered ORDER BY occurred_at DESC,record_id LIMIT 10001)t`
	var raw []byte
	if err := r.DB.QueryRow(ctx, query, workspace, q.Start, q.End, q.AccountID, q.Model, q.Search, q.Status, tolerance, q.Tier).Scan(&raw); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out) > 10000 {
		return nil, fmt.Errorf("export exceeds 10000 records; choose a narrower range or account")
	}
	return out, nil
}
func safeCSV(s string) string {
	if strings.HasPrefix(s, "=") || strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "@") {
		return "'" + s
	}
	return s
}
