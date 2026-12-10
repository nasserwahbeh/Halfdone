-- The engine's own tables.
create table workflows (
    id text primary key,
    status text not null default 'pending',
    input jsonb not null
);

create table steps (
    workflow_id text not null references workflows (id),
    name text not null,
    output jsonb not null,
    primary key (workflow_id, name)
);

-- The shop's tables.
create table products (
    name text primary key,
    price_cents integer not null,
    stock integer not null
);

insert into products values ('lamp', 2500, 10);

create table orders (
    id text primary key,
    product text not null references products (name),
    quantity integer not null,
    charge_id text not null
);
