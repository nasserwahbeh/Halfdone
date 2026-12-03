create table invoices (
    id text primary key,
    amount_cents integer not null,
    status text not null check (status in ('open', 'paid'))
);

create table ledger_entries (
    id uuid primary key default gen_random_uuid(),
    invoice_id text not null references invoices (id),
    amount_cents integer not null,
    recorded_at timestamptz not null default now()
);

create table handled_events (
    id text primary key,
    handled_at timestamptz not null default now()
);

insert into invoices (id, amount_cents, status) values
    ('invoice_1', 9900, 'open'),
    ('invoice_2', 2500, 'open');
