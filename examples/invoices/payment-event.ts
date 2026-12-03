import type { Pool } from 'pg';

export interface PaymentEvent {
    id: string;
    invoiceId: string;
}

export type HandlePaymentEvent = (pool: Pool, event: PaymentEvent) => Promise<void>;

export function isPaymentEvent(candidate: unknown): candidate is PaymentEvent {
    return (
        typeof candidate === 'object' &&
        candidate !== null &&
        'id' in candidate &&
        typeof candidate.id === 'string' &&
        'invoiceId' in candidate &&
        typeof candidate.invoiceId === 'string'
    );
}
