from dataclasses import dataclass
from typing import Protocol

from psycopg import Connection


@dataclass(frozen=True)
class Checkout:
    checkout_id: str
    product: str
    quantity: int


class Payments(Protocol):
    def charge(self, amount_cents: int, idempotency_key: str | None = None) -> None: ...


def read_total_cents(connection: Connection, checkout: Checkout) -> int:
    price_cents = connection.execute(
        "select price_cents from products where name = %s", (checkout.product,)
    ).fetchone()[0]

    return price_cents * checkout.quantity


def take_from_stock(connection: Connection, checkout: Checkout) -> None:
    connection.execute(
        "update products set stock = stock - %s where name = %s",
        (checkout.quantity, checkout.product),
    )
