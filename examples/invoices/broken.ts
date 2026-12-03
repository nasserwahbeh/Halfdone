import type { HandlePaymentEvent } from './payment-event.ts';

export const handlePaymentEvent: HandlePaymentEvent = async (pool, event) => {
    const marked = await pool.query('insert into handled_events (id) values ($1) on conflict do nothing', [event.id]);

    if (marked.rowCount === 0) {
        return;
    }

    await pool.query("update invoices set status = 'paid' where id = $1", [event.invoiceId]);

    await pool.query(
        'insert into ledger_entries (invoice_id, amount_cents) select id, amount_cents from invoices where id = $1',
        [event.invoiceId],
    );
};
