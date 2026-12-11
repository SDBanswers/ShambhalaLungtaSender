// denma: the hub's Billing page (views/denma-billing.html, cmd/denma_billing.go).
import Alpine from 'alpinejs';
import { api, urls } from '../main.js';
import { centerTable } from '../denma-hub-ui.js';
import * as u from '../utils.js';

// A month (YYYY-MM) as its name, such as "December 2026".
const monthName = (m) => new Date(`${m}-15T12:00:00Z`).toLocaleDateString(undefined, { month: 'long', year: 'numeric', timeZone: 'UTC' });

// A date (its YYYY-MM-DD part) as "January 1", with the year if asked.
const dayName = (d, year) => new Date(`${d.slice(0, 10)}T12:00:00Z`)
  .toLocaleDateString(undefined, { month: 'long', day: 'numeric', ...(year ? { year: 'numeric' } : {}), timeZone: 'UTC' });

function component() {
  return {
    ...centerTable('name', 'asc', 25),
    state: window._denmaBilling,
    rows: [],
    plan: {},
    planName: '',
    config: {},
    edit: {
      slug: '', name: '', plan_id: 0, now: false, waived_until: '', gifted: 0,
    },
    reportMonth: '',
    report: null,
    monthName,

    init() {
      this.newPlan();
      this.config = { ...this.state.config };
      this.reportMonth = this.state.months[0] || '';
      this.render();
      if (this.reportMonth) {
        this.loadReport();
      }
    },

    money(cents) {
      return `${(cents / 100).toFixed(2)} ${this.state.config.currency}`;
    },

    monthText() {
      return dayName(`${this.state.month}-01`, false);
    },

    // The month's last day.
    resetsText() {
      const d = new Date(`${this.state.resets_at.slice(0, 10)}T12:00:00Z`);
      d.setUTCDate(d.getUTCDate() - 1);
      return dayName(d.toISOString(), false);
    },

    planOf(id) {
      return this.state.plans.find((p) => p.id === id);
    },

    // The default plan, for centers without their own.
    defaultPlan() {
      return this.planOf(this.state.config.default_plan_id);
    },

    // The dialog's first choice: the default plan, or none.
    defaultText() {
      const d = this.defaultPlan();
      return d ? `The default plan (${d.name})` : 'No plan (no monthly limit)';
    },

    // The rows of the centers' table.
    render() {
      this.rows = this.state.centers.map((c) => {
        const p = this.planOf(c.plan_id);
        const next = this.planOf(c.next_plan_id);
        const limit = p ? c.monthly_limit + c.gifted : 0;
        const pct = limit ? Math.floor((c.sent * 100) / limit) : null;
        let state = 'none';
        if (p) {
          state = pct >= 80 ? 'high' : 'ok';
        }
        return {
          ...c,
          limit,
          state,
          sort: {
            name: c.name.toLowerCase(), plan: p ? p.monthly_limit : null, sent: c.sent, pct,
          },
          planText: p ? `${p.name}${c.on_default ? ' (default)' : ''}` : 'No plan',
          nextText: next && c.next_from ? `${next.name} from ${dayName(c.next_from, false)}` : '',
          waivedText: c.waived_until ? `Fee waived until ${dayName(c.waived_until, true)}` : '',
          giftText: p && c.gifted ? `${c.gifted.toLocaleString()} e-mails given this month` : '',
          pctText: pct === null ? '—' : `${pct}%`,
        };
      });
    },

    apply(state) {
      this.state = state;
      this.render();
    },

    newPlan() {
      this.plan = {
        id: 0, name: '', monthly_limit: 10000, price: 0, offered: true,
      };
      this.planName = '';
    },

    editPlan(p) {
      this.plan = {
        id: p.id, name: p.name, monthly_limit: p.monthly_limit, price: p.price_cents / 100, offered: p.offered,
      };
      this.planName = p.name;
      this.$root.querySelector('[data-testid="plan-name"]').focus();
    },

    async savePlan() {
      const body = {
        name: this.plan.name, monthly_limit: this.plan.monthly_limit, price_cents: Math.round(this.plan.price * 100), offered: this.plan.offered,
      };
      const p = this.plan.id;
      const state = p
        ? await api('plan', `/denma/billing/plans/${p}`, 'PUT', body)
        : await api('plan', '/denma/billing/plans', 'POST', body);
      this.apply(state);
      u.toast(p ? 'Saved the plan.' : 'Added the plan.', 'success');
      this.$root.querySelector('[data-testid="plan-form"]').reset(); // not shown as invalid while empty
      this.newPlan();
    },

    async deletePlan(p) {
      if (!(await u.confirm(`Delete the plan "${p.name}"? Past months' reports keep its name and price.`))) {
        return;
      }
      this.apply(await api('plan', `/denma/billing/plans/${p.id}`, 'DELETE'));
      u.toast('Deleted the plan.', 'success');
    },

    editCenter(c) {
      this.edit = {
        slug: c.slug, name: c.name, plan_id: c.next_plan_id || (c.on_default ? 0 : c.plan_id), now: false, waived_until: c.waived_until ? c.waived_until.slice(0, 10) : '',
        cur: c.plan_id,
        enabled: c.status === 'enabled',
        gifted: c.gifted,
        giftedWas: c.gifted,
      };
      this.$refs.centerDialog.showModal();
    },

    // Whether the plan chosen is smaller than the center's current one (the default applies at once).
    smaller() {
      if (!this.edit.plan_id) {
        return false;
      }
      const cur = this.planOf(this.edit.cur);
      const p = this.planOf(this.edit.plan_id);
      return !!(cur && p && (p.monthly_limit < cur.monthly_limit || (p.monthly_limit === cur.monthly_limit && p.price_cents < cur.price_cents)));
    },

    planHint() {
      if (!this.edit.plan_id) {
        return this.defaultPlan() ? 'Applies at once, and follows the default when it changes.' : 'Its campaigns and automations send without a monthly limit.';
      }
      if (this.smaller() && !this.edit.now) {
        return `A smaller plan applies from ${dayName(this.state.resets_at, false)}.`;
      }
      return 'Applies at once: campaigns waiting for room go on.';
    },

    // Whether the center in the dialog has, or will have, a plan to give e-mails on top of.
    hasPlan() {
      return !!(this.edit.plan_id || this.edit.cur || (this.defaultPlan() && this.edit.enabled));
    },

    async saveCenter() {
      const e = this.edit;
      this.apply(await api('center', `/denma/billing/centers/${encodeURIComponent(e.slug)}`, 'PUT', {
        plan_id: e.plan_id, now: e.now, waived_until: e.plan_id || this.defaultPlan() ? e.waived_until : '',
      }));
      if (this.hasPlan() && (e.gifted || 0) !== e.giftedWas) {
        this.apply(await api('center', `/denma/billing/centers/${encodeURIComponent(e.slug)}/gift`, 'PUT', { gifted: e.gifted || 0 }));
      }
      this.$refs.centerDialog.close();
      u.toast(`Saved ${e.name}'s plan.`, 'success');
      if (this.reportMonth === this.state.month) {
        this.loadReport();
      }
    },

    async saveConfig() {
      this.apply(await api('config', '/denma/billing/config', 'PUT', this.config));
      this.config = { ...this.state.config };
      u.toast('Saved.', 'success');
    },

    async loadReport() {
      if (!this.reportMonth) {
        return;
      }
      this.report = await api('report', `/denma/billing/report?month=${this.reportMonth}`);
    },

    csvURL() {
      return `${urls.api}/denma/billing/report?month=${this.reportMonth}&format=csv`;
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('denmaBilling', component);
}, { once: true });
