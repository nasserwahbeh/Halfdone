create table products (
    name text primary key,
    price_cents integer not null,
    stock integer not null check (stock >= 0)
);

create table orders (
    id bigint generated always as identity primary key,
    checkout_id uuid unique,
    product text not null references products (name),
    quantity integer not null check (quantity > 0),
    status text not null check (status in ('pending', 'paid')),
    created_at timestamptz not null default now()
);

insert into products (name, price_cents, stock) values
    ('lamp', 4500, 10),
    ('chair', 12000, 4);
