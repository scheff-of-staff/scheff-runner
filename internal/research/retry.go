package research

// Run again: a stopped project goes back in the queue when the operator
// asks (POST /retry, the dashboard's Run again). Nothing here calls a
// model or touches a run's saved state: the queue's next run does the
// work, and Run resumes with whatever the operator already answered.

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// MaxBudgetUSD is the most Retry sets a project's budget to. It is the
// dashboard's limit for a new research project, so running a project
// again can't give it more than starting one could.
const MaxBudgetUSD = 100

// Retry puts a failed or budget-parked project back in the queue
// (research_status: requested) and says so in its Log. budgetUSD, when
// given, becomes the project's budget. A project that has spent its
// budget is refused until it gets a higher one: the next run would park
// before its first model call.
//
// The errors are for the operator: they name no path on the server.
func (r *Researcher) Retry(slug string, budgetUSD *float64) error {
	if !vaultfs.SlugRe.MatchString(slug) {
		return errors.New("invalid project slug")
	}
	p, err := r.Vault.Load(slug)
	if err != nil {
		return fmt.Errorf("no research project called %s", slug)
	}
	was := p.FM["research_status"]
	switch was {
	case vaultfs.StatusFailed, vaultfs.StatusParkedBudget:
	case "":
		return fmt.Errorf("%s isn't stopped: it has no research state", slug)
	default:
		return fmt.Errorf("%s isn't stopped: it is %s", slug, was)
	}

	budget := p.BudgetUSD
	if budgetUSD != nil {
		budget = *budgetUSD
		if math.IsNaN(budget) || budget <= 0 || budget > MaxBudgetUSD {
			return fmt.Errorf("a budget must be more than $0 and at most $%d", MaxBudgetUSD)
		}
	}
	if budget > 0 && p.SpendUSD >= budget {
		if p.SpendUSD >= MaxBudgetUSD {
			return fmt.Errorf("%s has spent $%.2f, and a budget can be at most $%d", slug, p.SpendUSD, MaxBudgetUSD)
		}
		return fmt.Errorf("%s has spent $%.2f: it needs a budget above that to run again", slug, p.SpendUSD)
	}

	fields := map[string]string{
		"research_status": vaultfs.StatusRequested,
		"status":          vaultfs.CoarseStatus(vaultfs.StatusRequested),
	}
	line := fmt.Sprintf("**%s** — runner: asked to run again (was %s)", r.now().Format(time.RFC3339), was)
	if budget != p.BudgetUSD {
		fields["budget_usd"] = strconv.FormatFloat(budget, 'f', -1, 64)
		old := "none"
		if p.BudgetUSD > 0 {
			old = fmt.Sprintf("$%.2f", p.BudgetUSD)
		}
		line += fmt.Sprintf("; budget now $%.2f (was %s)", budget, old)
	}
	if err := r.Vault.SetFields(slug, fields, line); err != nil {
		r.log().Error("runner.vault_write", "slug", slug, "err", err.Error())
		return fmt.Errorf("%s couldn't be changed in the vault (the runner's log has the reason)", slug)
	}
	r.log().Info("runner.retry", "slug", slug, "was", was, "budget_usd", budget)
	return nil
}
