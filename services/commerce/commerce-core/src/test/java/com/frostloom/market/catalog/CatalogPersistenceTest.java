package com.frostloom.market.catalog;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.merchant.OptimisticLockException;
import com.frostloom.market.pricing.JdbcPriceRepository;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.List;
import java.util.Optional;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * The catalog and pricing adapters against a real MySQL.
 *
 * <p>These were the last pieces missing between the domain and a running
 * service: the merchant's product endpoints need a repository that can save a
 * product and read a published offer back, and pricing needs versioned rows.
 *
 * <p>The properties pinned here are database properties: a save is an insert
 * for a new draft and a version-guarded update for an existing one, so two
 * reviewers on the same screen cannot both publish; a price is a new row whose
 * version the publisher named; and an offer exists only for a published product
 * with a price.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class CatalogPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcCatalogRepository catalog;
    private static JdbcPriceRepository prices;

    @BeforeAll
    static void setUp() throws Exception {
        apply("db/migration/V1__account_merchant.sql");
        apply("db/migration/V2__catalog_pricing.sql");
        apply("db/migration/V5__catalog_entitlement_kind.sql");
        apply("db/migration/V10__product_details.sql");
        apply("db/migration/V16__product_category.sql");
        apply("db/migration/V17__product_sku.sql");
        catalog = new JdbcCatalogRepository(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
        prices = new JdbcPriceRepository(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    @AfterAll
    static void tearDown() {
        catalog.close();
        prices.close();
    }

    /**
     * Fails if a save of a new product does not return the assigned id. The
     * service hands that id to the merchant, and every later command names it.
     */
    @Test
    void aNewDraftIsStoredWithItsId() {
        Product saved = catalog.save(new Product(0L, 7L, "保温杯", "500ml", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));

        assertTrue(saved.id() > 0);
        Product read = catalog.findById(saved.id()).orElseThrow();
        assertEquals("保温杯", read.name());
        assertEquals(ProductStatus.DRAFT, read.status());
        assertEquals(EntitlementKind.NONE, read.entitlementKind());
    }

    /**
     * Fails if a save is an unconditional overwrite. Two reviewers who read
     * version 1 must not both publish; the first save moves the row to 2, and
     * the second, still claiming 1, matches no row and is refused rather than
     * silently winning.
     */
    @Test
    void aStaleSaveIsRefused() {
        Product saved = catalog.save(new Product(0L, 7L, "保温杯", "500ml", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));
        Product moved = catalog.save(new Product(saved.id(), 7L, saved.name(), saved.spec(), false,
                null, EntitlementKind.NONE, ProductStatus.PENDING_REVIEW, 2L));

        assertEquals(2L, moved.version(), "the save writes the next version");
        assertThrows(OptimisticLockException.class, () -> catalog.save(new Product(saved.id(), 7L,
                saved.name(), saved.spec(), false, null, EntitlementKind.NONE,
                ProductStatus.PUBLISHED, 2L)));
        assertEquals(ProductStatus.PENDING_REVIEW,
                catalog.findById(saved.id()).orElseThrow().status(), "the stale save wrote nothing");
    }

    /**
     * Fails if the membership check reads the wrong table or scope. Drafting is
     * guarded by the shop's membership rows, not by a role claim.
     */
    @Test
    void membershipIsReadFromTheShopsRows() throws Exception {
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            statement.execute("INSERT INTO shop_membership (subject_id, shop_id, role)"
                    + " VALUES ('owner-1', 8, 'OWNER')");
        }

        assertTrue(catalog.isMember("owner-1", 8L));
        assertFalse(catalog.isMember("outsider", 8L));
        assertFalse(catalog.isMember("owner-1", 9L));
    }

    /**
     * Fails if the product detail media and attributes are not frozen with the
     * row and read back intact. The merchant submits them with the draft and
     * the published offer serves the same snapshot.
     */
    @Test
    void aProductKeepsItsImagesAndAttributes() {
        List<String> images = List.of("https://cdn.example/tea-1.jpg", "/assets/tea-2.jpg");
        java.util.Map<String, String> attributes = new java.util.LinkedHashMap<>();
        attributes.put("材质", "304 不锈钢");
        attributes.put("容量", "500ml");
        Product saved = catalog.save(new Product(0L, 7L, "保温杯", "500ml", false, null,
                EntitlementKind.NONE, ProductStatus.PUBLISHED, 1L, images, attributes));

        Product read = catalog.findById(saved.id()).orElseThrow();

        assertEquals(images, read.images());
        assertEquals(attributes, read.attributes());
    }

    /**
     * Fails if a product loses its category across insert and update, or if an
     * old insert without a category stops defaulting to 精选.
     */
    @Test
    void aProductKeepsItsCategoryAndDefaultsToFeatured() {
        Product legacy = catalog.save(new Product(0L, 7L, "默认品类", "", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));
        assertEquals("精选", legacy.category());
        assertEquals("精选", catalog.findById(legacy.id()).orElseThrow().category());

        Product homed = catalog.save(new Product(0L, 7L, "桌灯", "燕麦白", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L, List.of(), java.util.Map.of(),
                "家居"));
        assertEquals("家居", catalog.findById(homed.id()).orElseThrow().category());

        Product moved = catalog.save(new Product(homed.id(), 7L, homed.name(), homed.spec(),
                false, null, EntitlementKind.NONE, ProductStatus.PENDING_REVIEW, 2L,
                homed.images(), homed.attributes(), "数码"));
        assertEquals("数码", catalog.findById(moved.id()).orElseThrow().category());
        assertTrue(catalog.findAll().stream().anyMatch(p -> p.id() == moved.id()
                && "数码".equals(p.category())));
    }

    /**
     * Fails if an AI product is stored without its kind. The CHECK would refuse
     * a physical product that credits, but the read path must also return the
     * kind so Trade can split fulfilment groups.
     */
    @Test
    void anAiProductKeepsItsKindAndPlan() {
        Product saved = catalog.save(new Product(0L, 7L, "AI 充值", "100 元", true, "plan-topup-100",
                EntitlementKind.CREDIT, ProductStatus.PUBLISHED, 1L));
        prices.publish(saved.id(), 9900L, 0L);

        Product read = catalog.findById(saved.id()).orElseThrow();
        assertEquals(EntitlementKind.CREDIT, read.entitlementKind());
        assertEquals("plan-topup-100", read.entitlementPlanRef());

        SellableOfferSnapshot offer = catalog.sellableOffer(saved.id(), saved.id()).orElseThrow();
        assertEquals(EntitlementKind.CREDIT, offer.entitlementKind());
        assertEquals(9900L, offer.priceCents());
    }

    /**
     * Fails if an unpublished product is offered. Trade asks before reserving;
     * a draft must return nothing rather than a price nobody agreed to.
     */
    @Test
    void aDraftIsNotSellableEvenWithAPrice() {
        Product saved = catalog.save(new Product(0L, 7L, "草稿", "", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));
        prices.publish(saved.id(), 1000L, 0L);

        assertTrue(catalog.sellableOffer(saved.id(), saved.id()).isEmpty());
    }

    /**
     * Fails if a price is published without the expected version. Two price
     * edits would otherwise overwrite each other with no record.
     */
    @Test
    void aPriceIsAVersionedRow() {
        long version = prices.publish(4242L, 1990L, 0L);
        assertEquals(1L, version);
        assertEquals(1L, prices.currentVersion(4242L));
        assertEquals(Optional.of(1990L), prices.priceOf(4242L));

        assertThrows(OptimisticLockException.class, () -> prices.publish(4242L, 2990L, 0L));
        assertEquals(2L, prices.publish(4242L, 2990L, 1L));
        assertEquals(Optional.of(2990L), prices.priceOf(4242L));
    }

    /**
     * Fails if counting is not scoped by shop. The draft limit is per shop; a
     * global count would refuse the first product of a new merchant.
     */
    @Test
    void theProductCountIsScopedByShop() {
        long before = catalog.countProductsFor(31L);
        catalog.save(new Product(0L, 31L, "甲", "", false, null, EntitlementKind.NONE,
                ProductStatus.DRAFT, 1L));
        catalog.save(new Product(0L, 31L, "乙", "", false, null, EntitlementKind.NONE,
                ProductStatus.DRAFT, 1L));

        assertEquals(before + 2, catalog.countProductsFor(31L));
        assertEquals(0, catalog.countProductsFor(32L));
    }

    /**
     * Fails if the shop's listing crosses shops or drops a row. The merchant
     * console shows this list; a missing product is one the merchant cannot
     * reach again, and a leaked one is another shop's unannounced draft.
     */
    @Test
    void theListingIsOneShopsRows() {
        Product mine = catalog.save(new Product(0L, 41L, "我的", "", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));
        Product theirs = catalog.save(new Product(0L, 42L, "别人的", "", false, null,
                EntitlementKind.NONE, ProductStatus.DRAFT, 1L));

        List<Product> listed = catalog.findByShop(41L);

        assertTrue(listed.stream().anyMatch(p -> p.id() == mine.id()));
        assertTrue(listed.stream().noneMatch(p -> p.id() == theirs.id()));
        assertTrue(listed.stream().allMatch(p -> p.shopId() == 41L));
    }

    // ---- helpers ----

    private static Connection open() throws SQLException {
        return DriverManager.getConnection(MYSQL.getJdbcUrl(), MYSQL.getUsername(),
                MYSQL.getPassword());
    }

    private static void apply(String resource) throws IOException, SQLException {
        String sql;
        try (InputStream in = CatalogPersistenceTest.class.getClassLoader()
                .getResourceAsStream(resource)) {
            assertTrue(in != null, resource + " must be on the test classpath");
            sql = new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
        try (Connection connection = open(); Statement statement = connection.createStatement()) {
            for (String part : splitStatements(sql)) {
                statement.execute(part);
            }
        }
    }

    private static List<String> splitStatements(String sql) {
        List<String> statements = new ArrayList<>();
        StringBuilder current = new StringBuilder();
        boolean inString = false;
        boolean inLineComment = false;
        for (int i = 0; i < sql.length(); i++) {
            char c = sql.charAt(i);
            if (inLineComment) {
                if (c == '\n') {
                    inLineComment = false;
                    current.append(c);
                }
                continue;
            }
            if (!inString && c == '-' && i + 1 < sql.length() && sql.charAt(i + 1) == '-') {
                inLineComment = true;
                i++;
                continue;
            }
            if (c == '\'') {
                if (inString && i + 1 < sql.length() && sql.charAt(i + 1) == '\'') {
                    current.append("''");
                    i++;
                    continue;
                }
                inString = !inString;
            }
            if (c == ';' && !inString) {
                if (!current.toString().isBlank()) {
                    statements.add(current.toString());
                }
                current.setLength(0);
                continue;
            }
            current.append(c);
        }
        if (!current.toString().isBlank()) {
            statements.add(current.toString());
        }
        return statements;
    }
}
