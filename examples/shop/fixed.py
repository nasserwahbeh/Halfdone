from psycopg import Connection

from checkout import Checkout, Payments, read_total_cents, take_from_stock


def place_order(connection: Connection, payments: Payments, checkout: Checkout) -> None:
    connection.execute(
        """
        insert into orders (checkout_id, product, quantity, status)
        values (%s, %s, %s, 'pending')
        on conflict (checkout_id) do nothing
        """,
        (checkout.checkout_id, checkout.product, checkout.quantity),
    )

    payments.charge(read_total_cents(connection, checkout), idempotency_key=checkout.checkout_id)

    with connection.transaction():
        paid = connection.execute(
            "update orders set status = 'paid' where checkout_id = %s and status = 'pending'",
            (checkout.checkout_id,),
        )

        if paid.rowcount == 1:
            take_from_stock(connection, checkout)
