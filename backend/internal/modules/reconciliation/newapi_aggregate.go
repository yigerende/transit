package reconciliation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"
	"transithub/backend/internal/modules/upstream"
)

var errBillingQueryTimeout = errors.New("上游统计查询超时")

// Only classify recognized messages. Never display arbitrary upstream text that
// may contain credentials or internal SQL details, or mislabel failures as login.
func billingRejection(value map[string]any) error {
	msg := strings.ToLower(text(value["message"]))
	for _, phrase := range []string{"查询超时", "统计超时", "query timeout", "query timed out", "statement timeout", "context deadline exceeded"} {
		if strings.Contains(msg, phrase) {
			return errBillingQueryTimeout
		}
	}
	for _, phrase := range []string{"未登录", "登录已过期", "请先登录", "unauthorized", "not logged in", "session expired"} {
		if strings.Contains(msg, phrase) {
			return errors.New("上游登录已过期，请在上游管理重新登录")
		}
	}
	return errors.New("上游拒绝账单查询，请检查该站点的统计接口")
}
func newAPIRange(start, end string, now time.Time) (int64, int64, error) {
	a, b, err := validateDates(start, end)
	if err != nil || b.Sub(a) >= 31*24*time.Hour {
		return 0, 0, errors.New("请选择不超过31天的有效日期范围")
	}
	last := b.AddDate(0, 0, 1).Unix() - 1
	if now.Unix() < last {
		last = now.Unix()
	}
	return a.Unix(), last, nil
}
func newAPIHourCount(start, end string, now time.Time) int {
	a, b, err := newAPIRange(start, end, now)
	if err != nil || b < a {
		return 0
	}
	return int((b - a + 3600) / 3600)
}

// A source request has its own timeout. The caller's full-query context bounds
// all windows combined, so queryTimeout never accidentally limits a whole day.
func (c *Client) newAPIAggregate(ctx context.Context, session upstream.Session, keyName, start, end string, requestTimeout time.Duration, progress func(int, int) error) (Aggregate, error) {
	result := Aggregate{Basis: "consumption_excludes_refunds"}
	first, last, err := newAPIRange(start, end, time.Now())
	if err != nil {
		return result, err
	}
	if strings.TrimSpace(keyName) == "" {
		return result, errors.New("上游Key名称为空，不能安全限定统计范围")
	}
	if session.QuotaPerUnit <= 0 || math.IsNaN(session.QuotaPerUnit) || math.IsInf(session.QuotaPerUnit, 0) {
		return result, errors.New("上游额度换算单位未确认")
	}
	if requestTimeout <= 0 {
		requestTimeout = 30 * time.Second
	}
	calls, segments := 0, 0
	var lastCall time.Time
	var fetch func(int64, int64) (*big.Rat, error)
	fetch = func(a, b int64) (*big.Rat, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if calls >= 2048 {
			return nil, errors.New("分段查询次数已达上限，请缩小账单日期范围")
		}
		if calls > 0 {
			if delay := c.statsInterval - time.Since(lastCall); delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
		}
		calls++
		params := url.Values{"type": {"2"}, "token_name": {keyName}, "start_timestamp": {strconv.FormatInt(a, 10)}, "end_timestamp": {strconv.FormatInt(b, 10)}}
		call, cancel := context.WithTimeout(ctx, requestTimeout)
		data, e := c.get(call, session, "/api/log/self/stat?"+params.Encode(), false, "")
		cancel()
		lastCall = time.Now()
		if e == nil {
			d := data
			if inner, ok := data["data"].(map[string]any); ok {
				d = inner
			}
			amount, ok := new(big.Rat).SetString(text(d["quota"]))
			if !ok {
				return nil, errors.New("汇总接口未返回有效消费额度，不以0代替")
			}
			segments++
			return amount, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(e, errBillingQueryTimeout) && !errors.Is(e, context.DeadlineExceeded) {
			return nil, e
		}
		length := b - a + 1
		if length <= 300 {
			return nil, fmt.Errorf("%w，5分钟范围仍未完成", errBillingQueryTimeout)
		}
		// 60m -> 30m -> 15m -> 5m, inclusive seconds with no gaps or overlap.
		step := (length + 1) / 2
		if length <= 900 {
			step = 300
		}
		sum := new(big.Rat)
		for left := a; left <= b; left += step {
			right := left + step - 1
			if right > b {
				right = b
			}
			amount, err := fetch(left, right)
			if err != nil {
				return nil, err
			}
			sum.Add(sum, amount)
		}
		return sum, nil
	}
	quota := new(big.Rat)
	done, total := 0, int((last-first+3600)/3600)
	for left := first; left <= last; left += 3600 {
		right := left + 3599
		if right > last {
			right = last
		}
		amount, e := fetch(left, right)
		if e != nil {
			return result, fmt.Errorf("%s–%s 汇总未完成（已完成%d/%d小时）：%w", time.Unix(left, 0).In(shanghai).Format("01-02 15:04:05"), time.Unix(right, 0).In(shanghai).Format("15:04:05"), done, total, e)
		}
		quota.Add(quota, amount)
		done++
		if progress != nil {
			if e = progress(done, total); e != nil {
				return result, e
			}
		}
	}
	unit, _ := new(big.Rat).SetString(strconv.FormatFloat(session.QuotaPerUnit, 'f', -1, 64))
	value := new(big.Rat).Quo(quota, unit).FloatString(12)
	result.Amount = &value
	result.Segments = segments
	result.FetchedAt = time.Now()
	return result, nil
}
