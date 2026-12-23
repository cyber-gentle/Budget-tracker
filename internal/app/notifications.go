package app

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"
)

const (
	noticeDays     = 7  // bills and debts are announced this many days ahead
	lowBalanceDays = 14 // how far ahead a low balance is worth a warning
	budgetNearPct  = 80 // share of a limit that counts as nearly used up
)

// Notice is one line under the header bell. Notices are worked out from the
// user's records each time, so they disappear by themselves once dealt with.
type Notice struct {
	// ID changes when the situation does (due soon, today, late), so the browser
	// shows it as new again. It holds no text the user typed.
	ID     string `json:"id"`
	Kind   string `json:"kind"`  // "bill", "debt", "budget", "balance"
	Level  string `json:"level"` // "urgent" or "soon"
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Amount string `json:"amount,omitempty"`
	Link   string `json:"link"`
	days   int
}

// GetNotices lists what needs the user's attention, most pressing first.
func (s *DBStore) GetNotices(username string) ([]Notice, error) {
	var (
		wg      sync.WaitGroup
		errs    [4]error
		subs    []Subscription
		debts   []Debt
		budgets *SmartBudgetReport
		cash    *CashFlowForecast
	)
	for i, load := range []func() error{
		func() (err error) { subs, err = s.GetSubscriptions(username); return },
		func() (err error) { debts, _, err = s.GetDebts(username); return },
		func() (err error) { budgets, err = s.GetSmartBudgetReport(username); return },
		func() (err error) {
			cash, err = s.GenerateCashFlowForecast(username, WhatIfSimulationParams{TimeframeDays: 30})
			return
		},
	} {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = load() }()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	now, curr := s.now(username), s.GetCurrency(username)
	notices := []Notice{}

	for _, sub := range subs {
		if sub.Status != "active" {
			continue
		}
		days := calendarDays(now, sub.NextDueDate) - 1
		if days > noticeDays {
			continue
		}
		stage, level := dueStage(days)
		notices = append(notices, Notice{
			ID:    fmt.Sprintf("bill:%d:%s:%s", sub.ID, sub.NextDueDate.Format("2006-01-02"), stage),
			Kind:  "bill",
			Level: level, Title: sub.Name, Detail: "Bill " + dueWords(days, sub.NextDueDate),
			Amount: formatMoney(sub.Amount, curr), Link: "/subscriptions", days: days,
		})
	}

	for _, d := range debts {
		if d.Status == "settled" || d.DueDate == nil || d.Remaining <= 0 {
			continue
		}
		days := calendarDays(now, *d.DueDate) - 1
		if days > noticeDays {
			continue
		}
		stage, level := dueStage(days)
		title := "You owe " + d.PersonName
		if d.Type == "owing_me" {
			title = d.PersonName + " owes you"
		}
		notices = append(notices, Notice{
			ID:   fmt.Sprintf("debt:%d:%s:%s", d.ID, d.DueDate.Format("2006-01-02"), stage),
			Kind: "debt", Level: level, Title: title, Detail: capitalFirst(dueWords(days, *d.DueDate)),
			Amount: formatMoney(d.Remaining, curr), Link: "/debts", days: days,
		})
	}

	for _, b := range budgets.Envelopes {
		if b.MonthlyLimit <= 0 || b.Spent/b.MonthlyLimit*100 < budgetNearPct {
			continue
		}
		n := Notice{Kind: "budget", Link: "/reports", Title: b.CategoryLabel + " budget"}
		stage := "near"
		switch {
		case b.Spent > b.MonthlyLimit:
			stage, n.Level = "over", "urgent"
			n.Detail, n.Amount = "Over your monthly limit by", formatMoney(b.Spent-b.MonthlyLimit, curr)
		case b.Spent == b.MonthlyLimit:
			stage, n.Level, n.days = "full", "soon", 1
			n.Detail = "You have used all of this month's limit"
		default:
			n.Level, n.days = "soon", 1
			n.Detail, n.Amount = "Almost used up. Left this month", formatMoney(b.MonthlyLimit-b.Spent, curr)
		}
		n.ID = fmt.Sprintf("budget:%s:%s:%s", b.Category, now.Format("2006-01"), stage)
		notices = append(notices, n)
	}

	// An account with no spending yet is empty, not running low.
	if days := cash.DaysUntilSafetyBreach; days >= 0 && days <= lowBalanceDays && cash.MonthlyRecurringSpend > 0 {
		n := Notice{Kind: "balance", Link: "/forecast", Level: "soon", days: days, Amount: formatMoney(cash.SafetyBuffer, curr)}
		stage := "soon"
		if cash.CurrentLiquidCash < cash.SafetyBuffer {
			stage, n.Level = "now", "urgent"
			n.Title, n.Detail = "Your money is low", "Now below your safety amount of"
		} else {
			n.Title = "Your money may run low"
			when := fmt.Sprintf("In %d days", days)
			switch days {
			case 0:
				when = "Today"
			case 1:
				when = "Tomorrow"
			}
			n.Detail = when + " it could drop below your safety amount of"
		}
		n.ID = fmt.Sprintf("balance:%s:%s", now.Format("2006-01"), stage)
		notices = append(notices, n)
	}

	sort.SliceStable(notices, func(i, j int) bool {
		if notices[i].Level != notices[j].Level {
			return notices[i].Level == "urgent"
		}
		return notices[i].days < notices[j].days
	})
	return notices, nil
}

func dueStage(days int) (stage, level string) {
	switch {
	case days < 0:
		return "late", "urgent"
	case days == 0:
		return "today", "urgent"
	}
	return "soon", "soon"
}

func dueWords(days int, date time.Time) string {
	switch {
	case days < -1:
		return fmt.Sprintf("was due %d days ago", -days)
	case days == -1:
		return "was due yesterday"
	case days == 0:
		return "due today"
	case days == 1:
		return "due tomorrow"
	}
	return "due " + date.Format("Monday, 2 Jan")
}

func capitalFirst(s string) string {
	return string(s[0]-'a'+'A') + s[1:]
}

func (app *App) HandleNotificationsAPI(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	notices, err := app.DB.GetNotices(username)
	if err != nil {
		log.Printf("notifications failed: %v", err)
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]any{"username": username, "notifications": notices})
}
