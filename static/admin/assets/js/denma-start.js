// denma: the confirmation before a campaign is started or scheduled (cmd/denma_start.go).
import { api } from './main.js';
import { toast } from './utils.js';

const FORMATS = {
  richtext: 'Rich text', html: 'Raw HTML', markdown: 'Markdown', plain: 'Plain text', visual: 'Visual',
};

export function denmaStartConfirm() {
  return {
    // What the dialog shows while it's open.
    startConfirm: null,
    _startResolve: null,

    // denmaConfirmStart shows campaign c's details before it's started or scheduled, resolving to whether confirmed.
    denmaConfirmStart(c, schedule) {
      const lists = (c.lists || []).filter((l) => l.id);
      const tags = c.subscriber_tags || [];
      this.startConfirm = {
        schedule,
        name: c.name || '',
        subject: c.subject || '',
        previewText: c.content_type !== 'plain' ? (c.preview_text || '').trim() : '',
        from: c.from_email || '',
        replyTo: (c.reply_to || '').trim(),
        lists: lists.map((l) => l.name || `#${l.id}`),
        tags,
        drip: null, // the other list's, from the check
        when: schedule && c.send_at
          ? new Date(c.send_at).toLocaleString(undefined, { dateStyle: 'full', timeStyle: 'short' })
          : 'Now',
        format: [FORMATS[c.content_type] || c.content_type, c.template_name].filter(Boolean).join(', '),
        attachments: (c.media || []).filter((m) => m.id).length,
        check: null, // cmd/denma_start.go's answer
        loading: true,
      };
      this.$refs.startDialog.showModal();

      const q = new URLSearchParams();
      lists.forEach((l) => q.append('list_id', l.id));
      tags.forEach((t) => q.append('tag', t));
      if (c.drip_list && c.drip_count > 0) {
        q.append('drip_list', c.drip_list);
        q.append('drip_count', c.drip_count);
        q.append('drip_random', String(!!c.drip_random));
      }
      if (schedule && c.send_at) {
        q.append('at', new Date(c.send_at).toISOString());
      }
      const shown = this.startConfirm;
      api('denma.start', `/denma/campaigns/${c.id}/start-check?${q}`)
        .then((d) => { shown.check = d; })
        .catch(() => {})
        .finally(() => { shown.loading = false; });

      return new Promise((resolve) => { this._startResolve = resolve; });
    },

    // Whether campaign payload p has what sending needs; if not, says so on the Campaign tab.
    denmaReadyToSend(p) {
      const missing = [];
      if (!(p.subject || '').trim()) {
        missing.push('a subject');
      }
      if (!p.lists.length && !p.subscriber_tags.length && !p.drip_list) {
        missing.push('lists, subscriber tags or people from another list');
      }
      if (!missing.length) {
        return true;
      }
      document.getElementById('campaign')?.click();
      toast(`Add ${missing.join(' and ')} before sending.`, 'danger');
      return false;
    },

    // What the other list adds, as the dialog says it.
    denmaStartDrip() {
      const d = this.startConfirm?.check?.drip;
      if (!d) {
        return '';
      }
      if (d.held) {
        return `None now: ${d.held}.`;
      }
      let how = 'at random';
      if (d.picked_at) {
        how = 'picked already';
      } else if (!d.random) {
        how = 'in turn: never picked before';
        if (d.never === 0) {
          how = 'in turn: those picked longest ago';
        } else if (d.never < d.adds) {
          how = `in turn: ${d.never.toLocaleString()} never picked, then those picked longest ago`;
        }
      }
      let out = `${d.adds.toLocaleString()} from ${d.list_name || 'its list'} (${how})`;
      if (!d.picked_at && d.adds < d.count) {
        out += `; only ${d.available.toLocaleString()} left to pick`;
      }
      return out;
    },

    // The center's reply-to when the campaign has none, or the From.
    denmaStartReplyTo() {
      const s = this.startConfirm;
      if (s.replyTo) {
        return s.replyTo;
      }
      if (s.check?.reply_to) {
        return `${s.check.reply_to} (the center's)`;
      }
      return s.check ? 'The From address' : '…';
    },

    // What the center's monthly limit holds back until next month, if anything.
    denmaStartOverMonth() {
      const c = this.startConfirm?.check;
      const m = c?.month;
      if (!m || m.left < 0 || c.recipients <= m.left) {
        return '';
      }
      const day = new Date(`${m.resets_at.slice(0, 10)}T12:00:00Z`).toLocaleDateString(undefined, { month: 'long', day: 'numeric', timeZone: 'UTC' });
      const month = new Date(`${m.month.slice(0, 10)}T12:00:00Z`).toLocaleDateString(undefined, { month: 'long', timeZone: 'UTC' });
      if (m.monthly_limit === 0) {
        return 'The center\'s plan has no campaign e-mails: this waits until it moves to a plan that has some.';
      }
      if (m.left === 0) {
        return `The center has sent all ${m.monthly_limit.toLocaleString()} e-mails of its plan in ${month}: this waits until ${day}.`;
      }
      return `The center's plan leaves room for ${m.left.toLocaleString()} more e-mails in ${month}; the rest wait until ${day}.`;
    },

    // Whether the center's daily cap holds some of it back.
    denmaStartOverCap() {
      const c = this.startConfirm?.check;
      return c && c.sending.left >= 0 && c.recipients > c.sending.left;
    },

    // When the center's sending hours hold it back, if they do.
    denmaStartGoes() {
      const h = this.startConfirm?.check?.hours;
      if (!h || !h.goes) {
        return '';
      }
      return new Date(h.goes).toLocaleString(undefined, { dateStyle: 'full', timeStyle: 'short' });
    },

    // The dialog closed: confirmed, or not (Cancel, Esc).
    denmaStartDone(ok) {
      const resolve = this._startResolve;
      this._startResolve = null;
      if (this.$refs.startDialog.open) {
        this.$refs.startDialog.close();
      }
      if (resolve) {
        resolve(ok);
      }
    },
  };
}
