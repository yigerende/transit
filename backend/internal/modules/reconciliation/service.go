package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type Sessions interface {
	RequireSession(context.Context, string, string) (upstream.Session, error)
}
type Sites interface {
	ListForAccount(context.Context, string, string) []upstream.Response
	GetSite(context.Context, string) (*upstream.Site, error)
}
type Workspaces interface {
	RequireCurrentID(context.Context, string) (string, error)
}
type Service struct {
	Repo       *Repository
	Client     *Client
	Sessions   Sessions
	Sites      Sites
	Workspaces Workspaces
	wake       chan struct{}
	wg         sync.WaitGroup
}

func NewService(r *Repository, s Sessions, sites Sites, w Workspaces) *Service {
	return &Service{Repo: r, Client: NewClient(), Sessions: s, Sites: sites, Workspaces: w, wake: make(chan struct{}, 1)}
}
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *Service) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-s.wake:
			}
			s.tick(ctx)
		}
	}()
}
func (s *Service) Wait() { s.wg.Wait() }
func (s *Service) tick(ctx context.Context) {
	rows, err := s.Repo.DB.Query(ctx, `SELECT user_id,workspace_id FROM reconciliation_settings WHERE next_run_at<=now() AND ((settings->>'enabled')::boolean OR requested) ORDER BY next_run_at LIMIT 10`)
	if err != nil {
		return
	}
	type work struct{ user, id string }
	jobs := []work{}
	for rows.Next() {
		var w work
		if rows.Scan(&w.user, &w.id) == nil {
			jobs = append(jobs, w)
		}
	}
	rows.Close()
	for _, w := range jobs {
		if ctx.Err() != nil {
			return
		}
		if err := s.RunRound(ctx, w.user, w.id); err != nil {
			log.Printf("[reconciliation] round failed workspace=%s error=%s", w.id, err)
		}
	}
}
func (s *Service) site(ctx context.Context, user, workspace, id string) (*upstream.Site, error) {
	site, err := s.Sites.GetSite(ctx, id)
	if err != nil || site == nil || site.UserID != user || site.AdminAccountID != workspace || site.Session == nil {
		return nil, errors.New("upstream login unavailable in this workspace")
	}
	return site, nil
}
func (s *Service) Inventory(ctx context.Context, user, workspace string) error {
	session, err := s.Sessions.RequireSession(ctx, user, workspace)
	if err != nil {
		return errors.New("client administrator login expired")
	}
	accounts, err := s.Client.Accounts(ctx, session)
	if err != nil {
		return err
	}
	return s.Repo.SaveInventory(ctx, workspace, accounts)
}
func (s *Service) Keys(ctx context.Context, user, workspace, id string) ([]Key, error) {
	site, err := s.site(ctx, user, workspace, id)
	if err != nil {
		return nil, err
	}
	return s.Client.Keys(ctx, *site.Session)
}
func (s *Service) Bind(ctx context.Context, user, workspace string, b Binding) error {
	if !b.Confirmed {
		return errors.New("confirm the account and upstream key relationship")
	}
	keys, err := s.Keys(ctx, user, workspace, b.SiteID)
	if err != nil {
		return err
	}
	var selected *Key
	for i := range keys {
		if keys[i].ID == b.KeyID {
			selected = &keys[i]
		}
	}
	if selected == nil {
		return errors.New("upstream key not found")
	}
	site, err := s.site(ctx, user, workspace, b.SiteID)
	if err != nil {
		return err
	}
	if site.Platform == upstream.PlatformNewAPI {
		for _, k := range keys {
			if k.ID != selected.ID && k.Name == selected.Name {
				return errors.New("upstream has duplicate key names; use distinct names for reliable billing lookup")
			}
		}
	}
	return s.Repo.Bind(ctx, workspace, b, *selected)
}
func (s *Service) prepare(ctx context.Context, user, workspace string, cfg Settings) (map[string]upstream.Session, error) {
	if err := s.Inventory(ctx, user, workspace); err != nil {
		return nil, err
	}
	client, err := s.Sessions.RequireSession(ctx, user, workspace)
	if err != nil {
		return nil, errors.New("client login expired")
	}
	accounts, err := s.Repo.Accounts(ctx, workspace)
	if err != nil {
		return nil, err
	}
	sessions := map[string]upstream.Session{}
	sources := []Source{}
	seen := map[string]bool{}
	keyCache := map[string][]Key{}
	siteCache := map[string]*upstream.Site{}
	failures := map[string]error{}
	for _, a := range accounts {
		if !a.Eligible {
			continue
		}
		siteID, keyID := "", ""
		if a.BindingState == "bound" {
			siteID, keyID = a.SiteID, a.KeyID
		}
		cs := Source{ID: sourceID("client", a.ID, siteID, keyID), Side: "client", AccountID: a.ID, SiteID: siteID, KeyID: keyID, Platform: "sub2api"}
		sources = append(sources, cs)
		sessions[cs.ID] = client
		if siteID == "" {
			continue
		}
		site := siteCache[siteID]
		if site == nil && failures[siteID] == nil {
			site, e := s.site(ctx, user, workspace, siteID)
			if e != nil {
				failures[siteID] = e
			} else {
				siteCache[siteID] = site
				keys, e := s.Client.Keys(ctx, *site.Session)
				if e != nil {
					failures[siteID] = e
				} else {
					keyCache[siteID] = keys
				}
			}
		}
		site = siteCache[siteID]
		if e := failures[siteID]; e != nil {
			_, _ = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_accounts SET binding_note=$3 WHERE workspace_id=$1 AND site_id=$2`, workspace, siteID, e.Error())
			continue
		}
		var key *Key
		for i := range keyCache[siteID] {
			if keyCache[siteID][i].ID == keyID {
				key = &keyCache[siteID][i]
			}
		}
		if key == nil {
			_, _ = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_accounts SET binding_note='上游 Key 已不可查询，请检查绑定' WHERE workspace_id=$1 AND account_id=$2`, workspace, a.ID)
			continue
		}
		duplicate := false
		for _, k := range keyCache[siteID] {
			if site.Platform == upstream.PlatformNewAPI && k.ID != key.ID && k.Name == key.Name {
				duplicate = true
			}
		}
		if duplicate {
			_, _ = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_accounts SET binding_note='上游 Key 同名，账单无法唯一归属' WHERE workspace_id=$1 AND account_id=$2`, workspace, a.ID)
			continue
		}
		_ = s.Repo.MarkKeyName(ctx, workspace, siteID, keyID, key.Name)
		_, _ = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_accounts SET binding_note='' WHERE workspace_id=$1 AND account_id=$2`, workspace, a.ID)
		us := Source{ID: sourceID("upstream", "", siteID, keyID), Side: "upstream", SiteID: siteID, KeyID: keyID, KeyName: key.Name, Platform: string(site.Platform)}
		if !seen[us.ID] {
			sources = append(sources, us)
			sessions[us.ID] = *site.Session
			seen[us.ID] = true
		}
	}
	if err := s.Repo.PrepareSources(ctx, workspace, sources, cfg, time.Now()); err != nil {
		return nil, err
	}
	return sessions, nil
}
func prepareWindow(p Progress, cfg Settings, now time.Time) (Progress, bool) {
	full := p.LastFull == nil || now.Sub(*p.LastFull) >= 24*time.Hour
	if p.Source.Platform == "newapi" {
		if p.End == 0 || p.Complete {
			start := p.Day.Unix()
			if !full && p.Until != nil {
				candidate := p.Until.Add(-10 * time.Minute).Unix()
				if candidate > start {
					start = candidate
				}
			}
			end := p.Day.AddDate(0, 0, 1).Unix() - 1
			latest := now.Add(-3 * time.Minute).Unix()
			if latest < end {
				end = latest
			}
			// Freeze a one-hour window. Older New API deployments cap totals at 10,000.
			if end > start+3599 {
				end = start + 3599
			}
			p.Start, p.End, p.Page = start, end, 1
			p.Signature = ""
		}
	} else if p.Complete && full {
		p.Page = 1
		p.Signature = ""
	}
	if p.Page == 1 {
		p.Size = cfg.BatchSize
	}
	return p, full
}
func (s *Service) process(ctx context.Context, workspace string, p Progress, cfg Settings, session upstream.Session) (int, error) {
	now := time.Now()
	p, full := prepareWindow(p, cfg, now)
	if p.Source.Platform == "newapi" && p.End < p.Start {
		return 0, errors.New("waiting for upstream settlement")
	}
	page, err := s.Client.Usage(ctx, session, p)
	if err != nil {
		return 0, err
	}
	sig := pageSignature(page.Items)
	if !p.Complete && p.Page > 1 && len(page.Items) > 0 && sig == p.Signature {
		return 0, errors.New("upstream repeated a billing page; pagination paused")
	}
	records := make([]Record, 0, len(page.Items))
	seen := map[string]bool{}
	for _, m := range page.Items {
		rec, keep, e := parseRecord(m, p, session.QuotaPerUnit)
		if e != nil {
			return 0, e
		}
		if !keep {
			continue
		}
		if seen[rec.ID] {
			return 0, errors.New("duplicate billing identity in the same page")
		}
		seen[rec.ID] = true
		records = append(records, rec)
	}
	done := len(page.Items) < page.Size
	if p.Source.Platform != "newapi" && page.TotalKnown && int64(p.Page*page.Size) >= page.Total {
		done = true
	}
	// New API deployments can cap their reported total; only an exhausted page closes the window.
	if err = s.Repo.SavePage(ctx, workspace, p, records, page, done, cfg, now, full); err != nil {
		return 0, err
	}
	return len(page.Items), nil
}
func (s *Service) RunRound(ctx context.Context, user, workspace string) (resultErr error) {
	conn, err := s.Repo.DB.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, "reconciliation:"+workspace).Scan(&locked); err != nil || !locked {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, "reconciliation:"+workspace)
	cfg, err := s.Repo.Settings(ctx, user, workspace)
	if err != nil {
		return err
	}
	_, err = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_settings SET requested=false WHERE workspace_id=$1`, workspace)
	if err != nil {
		return err
	}
	// A previous interrupted round remains visible as interrupted rather than running forever.
	_, _ = s.Repo.DB.Exec(ctx, `UPDATE reconciliation_runs SET status='interrupted',finished_at=now(),error='服务重启后已续传' WHERE workspace_id=$1 AND status='running'`, workspace)
	var runID int64
	if err = s.Repo.DB.QueryRow(ctx, `INSERT INTO reconciliation_runs(workspace_id) VALUES($1) RETURNING id`, workspace).Scan(&runID); err != nil {
		return err
	}
	var pages, read atomic.Int64
	var failed atomic.Int64
	defer func() {
		finalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		status := "success"
		msg := ""
		if resultErr != nil {
			status = "failed"
			msg = resultErr.Error()
		} else if failed.Load() > 0 {
			status = "partial"
			msg = fmt.Sprintf("%d 个来源页面等待重试", failed.Load())
		}
		_, _ = s.Repo.DB.Exec(finalCtx, `UPDATE reconciliation_runs SET finished_at=now(),pages=$2,rows_read=$3,status=$4,error=$5 WHERE id=$1`, runID, pages.Load(), read.Load(), status, msg)
		_, _ = s.Repo.DB.Exec(finalCtx, `UPDATE reconciliation_settings SET last_run_at=now(),last_error=$2,next_run_at=CASE WHEN requested THEN now() WHEN $2<>'' THEN now()+interval '2 minutes' ELSE greatest(now()+interval '30 seconds',coalesce((SELECT min(p.next_attempt_at) FROM reconciliation_progress p JOIN reconciliation_sources src USING(workspace_id,source_id) WHERE p.workspace_id=$1 AND src.active),now()+($3 * interval '1 minute'))) END WHERE workspace_id=$1`, workspace, msg, cfg.SyncMinutes)
	}()
	prepCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	sessions, err := s.prepare(prepCtx, user, workspace, cfg)
	cancel()
	if err != nil {
		return err
	}
	roundCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.RoundSeconds)*time.Second)
	defer cancel()
	for pages.Load() < int64(cfg.MaxPages) && roundCtx.Err() == nil {
		tasks, err := s.Repo.Tasks(roundCtx, workspace, cfg.Concurrency, time.Now())
		if err != nil {
			if roundCtx.Err() != nil {
				break
			}
			return err
		}
		if len(tasks) == 0 {
			break
		}
		var workers sync.WaitGroup
		for _, task := range tasks {
			session, ok := sessions[task.Source.ID]
			if !ok {
				continue
			}
			workers.Add(1)
			go func(p Progress, session upstream.Session) {
				defer workers.Done()
				callCtx, stop := context.WithTimeout(roundCtx, time.Duration(cfg.QueryTimeout)*time.Second)
				defer stop()
				n, e := s.process(callCtx, workspace, p, cfg, session)
				pages.Add(1)
				read.Add(int64(n))
				if e != nil {
					// The round budget ends a batch, not the source's availability.
					// The page transaction has rolled back, so its cursor can resume.
					if roundCtx.Err() != nil {
						return
					}
					failed.Add(1)
					failCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
					s.Repo.FailTask(failCtx, workspace, p, e)
					done()
				}
			}(task, session)
		}
		workers.Wait()
	}
	if err := s.dailyReport(ctx, workspace, cfg); err != nil {
		log.Printf("[reconciliation] daily report pending workspace=%s", workspace)
	}
	// Retention only touches this module's local tables, in bounded batches.
	_, _ = s.Repo.DB.Exec(ctx, `DELETE FROM reconciliation_records WHERE ctid IN (SELECT ctid FROM reconciliation_records WHERE workspace_id=$1 AND day<$2::date LIMIT 5000)`, workspace, dayText(time.Now().AddDate(0, 0, -cfg.RetentionDays)))
	return nil
}
func (s *Service) dailyReport(ctx context.Context, workspace string, cfg Settings) error {
	now := time.Now().In(shanghai)
	if now.Format("15:04") < cfg.DailyTime {
		return nil
	}
	date := dayText(now.AddDate(0, 0, -1))
	report, err := s.Repo.Report(ctx, workspace, ReportQuery{Start: date, End: date, Tab: "overview", Page: 1, Size: 30})
	if err != nil {
		return err
	}
	b, _ := json.Marshal(report)
	_, err = s.Repo.DB.Exec(ctx, `INSERT INTO reconciliation_daily_reports(workspace_id,day,report) VALUES($1,$2,$3) ON CONFLICT(workspace_id,day) DO UPDATE SET report=EXCLUDED.report,updated_at=now()`, workspace, date, b)
	return err
}
