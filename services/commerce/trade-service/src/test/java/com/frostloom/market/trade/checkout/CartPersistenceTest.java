package com.frostloom.market.trade.checkout;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.trade.MigrationSql;
import java.util.List;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The cart against a real MySQL.
 *
 * <p>A cart is one row per buyer plus one row per SKU, and its version is what
 * a checkout preview binds to. The two properties that matter are therefore
 * database properties, not service properties: the version must move on every
 * change (or a stale preview confirms a cart the buyer no longer has), and a
 * re-added SKU must merge rather than create a second row (or the same goods is
 * paid for twice).
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CartPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("trade").withUsername("trade");

    private static JdbcCartRepository carts;
    private static CartService service;

    @BeforeAll
    static void setUp() throws Exception {
        for (String sql : MigrationSql.statements("db/migration/V9__cart.sql")) {
            apply(sql);
        }
        carts = new JdbcCartRepository(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        service = new CartService(carts);
    }

    @AfterAll
    static void tearDown() {
        carts.close();
    }

    private String subject;

    @BeforeEach
    void freshSubject() {
        // Each test gets its own buyer so the rows do not interact.
        subject = "buyer-" + System.nanoTime();
    }

    /**
     * Fails if adding a SKU creates a second row. A buyer who clicks "add"
     * twice on the same goods must see one line with two units, not two lines.
     */
    @Test
    void addingTheSameSkuMergesIntoOneLine() {
        service.add(subject, 1001L, 11L, 7L, 1, "add-1");
        service.add(subject, 1001L, 11L, 7L, 2, "add-2");

        List<CartLine> lines = carts.linesFor(subject);

        assertEquals(1, lines.size(), "one SKU is one line");
        assertEquals(3, lines.get(0).quantity(), "the quantities are summed");
    }

    /**
     * Fails if the cart version does not move on a change. A preview binds to
     * the version it saw; a change that leaves the version alone lets that
     * preview confirm a cart that is no longer the buyer's.
     */
    @Test
    void everyChangeMovesTheCartVersion() {
        long empty = carts.versionFor(subject);

        service.add(subject, 1001L, 11L, 7L, 1, "add-1");
        long afterAdd = carts.versionFor(subject);
        service.setQuantity(subject, 1001L, 3);
        long afterSet = carts.versionFor(subject);
        service.remove(subject, 1001L);
        long afterRemove = carts.versionFor(subject);

        assertTrue(afterAdd > empty, "add moves the version: " + empty + " -> " + afterAdd);
        assertTrue(afterSet > afterAdd, "set moves the version: " + afterAdd + " -> " + afterSet);
        assertTrue(afterRemove > afterSet, "remove moves the version: " + afterSet + " -> " + afterRemove);
        assertTrue(carts.linesFor(subject).isEmpty(), "the removed line is gone");
    }

    /**
     * Fails if a retried add applies twice. The idempotency key is the client's
     * command; the same command delivered twice is one line change.
     */
    @Test
    void aRetriedAddIsAppliedOnce() {
        service.add(subject, 1001L, 11L, 7L, 2, "add-1");
        long version = carts.versionFor(subject);

        service.add(subject, 1001L, 11L, 7L, 2, "add-1");

        assertEquals(2, carts.linesFor(subject).get(0).quantity(), "the retry added nothing");
        assertEquals(version, carts.versionFor(subject), "the retry moved no version");
    }

    /**
     * Fails if setting a quantity to zero leaves the row. Zero is the buyer
     * removing the line, and a zero-quantity line would be an order line of
     * nothing.
     */
    @Test
    void settingQuantityToZeroRemovesTheLine() {
        service.add(subject, 1001L, 11L, 7L, 2, "add-1");

        service.setQuantity(subject, 1001L, 0);

        assertTrue(carts.linesFor(subject).isEmpty());
    }

    /**
     * Fails if one buyer can see another's cart. The subject is the scope, and
     * a query without it would merge every buyer into one basket.
     */
    @Test
    void aCartIsScopedToItsBuyer() {
        service.add(subject, 1001L, 11L, 7L, 1, "add-1");
        String other = subject + "-other";

        assertTrue(carts.linesFor(other).isEmpty(), "another buyer's cart is empty");
        assertEquals(0, carts.versionFor(other));
    }

    /**
     * Fails if a line is accepted with no quantity. A zero-quantity cart line
     * is not a purchase and would break the preview's non-empty check.
     */
    @Test
    void aLineNeedsAPositiveQuantity() {
        assertThrows(IllegalArgumentException.class,
                () -> service.add(subject, 1001L, 11L, 7L, 0, "add-1"));
        assertThrows(IllegalArgumentException.class,
                () -> service.setQuantity(subject, 1001L, -1));
    }

    private static void apply(String sql) throws Exception {
        try (var connection = java.sql.DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                var statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }
}
