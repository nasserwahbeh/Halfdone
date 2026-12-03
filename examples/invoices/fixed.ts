import type { PoolClient } from 'pg';

import type { HandlePaymentEvent, PaymentEvent } from './payment-event.ts';

export const handlePaymentEvent: HandlePaymentEvent = async (pool, event) => {
    const client = await pool.connect();

    try {
        await client.query('begin');
        await recordPayment(client, event);
        await client.query('commit');
    } catch (error) {
        await client.query('rollback');
        throw error;
    } finally {
        client.release();
    }
};

async function recordPayment(client: PoolClient, event: PaymentEvent): Promise<void> {
    const marked = await client.query('insert into handled_events (id) values ($1) on conflict do nothing', [event.id]);

    if (marked.rowCount === 0) {
        return;
    }

    await client.query("update invoices set status = 'paid' where id = $1", [event.invoiceId]);

    await client.query(
        'insert into ledger_entries (invoice_id, amount_cents) select id, amount_cents from invoices where id = $1',
        [event.invoiceId],
    );
}
