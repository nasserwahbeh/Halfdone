from psycopg import Connection

from checkout import Checkout, Payments, read_total_cents, take_from_stock


def place_order(connection: Connection, payments: Payments, checkout: Checkout) -> None:
    order_id = connection.execute(
        """
        insert into orders (product, quantity, status)
        values (%s, %s, 'pending')
        returning id
        """,
        (checkout.product, checkout.quantity),
    ).fetchone()[0]

    payments.charge(read_total_cents(connection, checkout))
    take_from_stock(connection, checkout)
    connection.execute("update orders set status = 'paid' where id = %s", (order_id,))
