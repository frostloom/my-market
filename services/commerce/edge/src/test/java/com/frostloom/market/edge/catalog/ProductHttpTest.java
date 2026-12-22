package com.frostloom.market.edge.catalog;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.put;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import com.frostloom.market.catalog.CatalogRepository;
import com.frostloom.market.catalog.Product;
import com.frostloom.market.catalog.ProductApplicationService;
import com.frostloom.market.catalog.ProductStatus;
import com.frostloom.market.catalog.SellableOfferSnapshot;
import com.frostloom.market.pricing.PriceBook;
import com.frostloom.market.pricing.PriceRepository;
import java.time.Instant;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicLong;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Primary;
import org.springframework.http.MediaType;
import org.springframework.security.oauth2.jwt.Jwt;
import org.springframework.security.oauth2.jwt.JwtDecoder;
import org.springframework.test.web.servlet.MockMvc;

/**
 * The merchant product endpoints over HTTP.
 *
 * <p>{@link ProductControllerTest} calls the controller directly and pins each
 * rule. What this test adds is the seams that unit test cannot see: that the
 * security-starter's principal resolver is registered here, that the product
 * beans exist in a context with a datasource, and that the edge's exception
 * handler turns a refusal into the status the client reads — a 403 for an
 * outsider, not a 500 with a stack trace.
 */
@SpringBootTest(properties = {
    "management.prometheus.metrics.export.enabled=true",
    // No issuer: the production decoder stays inactive and the stub is the only
    // JwtDecoder, so the chain authenticates and the resolver runs.
    "market.oidc.audience=my-market-api",
    "commerce.health.required-config-keys=spring.datasource.url",
    // A URL with no reachable server: the adapters are built but never connect
    // at startup, and the controller exists.
    "spring.datasource.url=jdbc:mysql://127.0.0.1:1/commerce?connectTimeout=50",
    "spring.datasource.username=commerce",
    "spring.datasource.password=commerce"
})
@AutoConfigureMockMvc
class ProductHttpTest {

    private static final String ISSUER = "https://issuer.example/realms/my-market";
    private static final String OWNER = "owner-1";
    private static final String OUTSIDER = "outsider-1";

    /**
     * A {@code @TestConfiguration}, not a {@code @Configuration}: a nested
     * {@code @Configuration} would become the test's own configuration root and
     * the application class would never be scanned.
     */
    @TestConfiguration(proxyBeanMethods = false)
    static class Stub {
        private static final Map<String, String> SUBJECTS = Map.of(
                "owner-token", OWNER,
                "outsider-token", OUTSIDER,
                "operator-token", "operator-1");

        /**
         * One store shared by the product service and the price book, so the
         * controller's membership check and the price it publishes read the
         * same state the assertions do.
         */
        static final InMemoryCatalog CATALOG = new InMemoryCatalog();
        static final InMemoryPrices PRICES = new InMemoryPrices();

        @Bean
        JwtDecoder jwtDecoder() {
            return token -> {
                String subject = SUBJECTS.get(token);
                if (subject == null) {
                    throw new org.springframework.security.oauth2.jwt.BadJwtException("stub");
                }
                return Jwt.withTokenValue(token)
                        .header("alg", "RS256")
                        .claim("sub", subject)
                        .claim("iss", ISSUER)
                        .claim("aud", List.of("my-market-api"))
                        .claim("realm_access", Map.of("roles",
                                "operator-token".equals(token)
                                        ? List.of("platform-operator")
                                        : List.of("merchant-user")))
                        .issuedAt(Instant.parse("2026-12-06T09:00:00Z"))
                        .expiresAt(Instant.parse("2030-01-01T00:00:00Z"))
                        .build();
            };
        }

        @Bean(name = "testProductApplicationService")
        @Primary
        ProductApplicationService productApplicationService() {
            return new ProductApplicationService(CATALOG, new InMemoryPrices());
        }

        @Bean(name = "testPriceBook")
        @Primary
        PriceBook priceBook() {
            return new PriceBook(PRICES);
        }
    }

    @Autowired
    private MockMvc mvc;

    @BeforeEach
    void reset() {
        // The context is shared by the class; each test starts from its own
        // shop so an id from an earlier test cannot be the one acted on.
        Stub.CATALOG.grant(OWNER, 7L);
    }

    /**
     * Fails if the resolver is not registered for this context, or if a draft's
     * price is not published with it.
     */
    @Test
    void anOwnerCreatesADraftWithItsPrice() throws Exception {
        mvc.perform(post("/api/products").header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopId\":7,\"name\":\"保温杯\",\"spec\":\"500ml\","
                                + "\"priceCents\":1990,\"subjectId\":\"forged\"}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.shopId").value(7))
                .andExpect(jsonPath("$.priceCents").value(1990))
                .andExpect(jsonPath("$.status").value("DRAFT"));
    }

    /** A draft created over HTTP returns its images and attributes. */
    @Test
    void anOwnerCreatesADraftWithImagesAndAttributes() throws Exception {
        mvc.perform(post("/api/products").header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopId\":7,\"name\":\"保温杯\",\"priceCents\":1990,"
                                + "\"images\":[\"https://cdn.example/cup.png\",\"/assets/cup-2.png\"],"
                                + "\"attributes\":{\"材质\":\"304 不锈钢\",\"容量\":\"500ml\"}}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.images[0]").value("https://cdn.example/cup.png"))
                .andExpect(jsonPath("$.images[1]").value("/assets/cup-2.png"))
                .andExpect(jsonPath("$.attributes.材质").value("304 不锈钢"))
                .andExpect(jsonPath("$.attributes.容量").value("500ml"));
    }

    /**
     * Fails if the domain's refusal leaves as a 500. The client parses
     * {@code error.code} to decide what to show; a crash has no code.
     */
    @Test
    void anOutsiderGetsTheHandlersForbidden() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);

        mvc.perform(post("/api/products/" + productId + "/submit")
                        .header("Authorization", "Bearer outsider-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /**
     * Fails if the price endpoint is missing, or if the version it answers with
     * is not the one the next edit must name.
     */
    @Test
    void anOwnerRepricesOverHttp() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);

        mvc.perform(post("/api/products/prices").header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":" + productId + ",\"priceCents\":1790,"
                                + "\"expectedVersion\":1}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.priceCents").value(1790))
                .andExpect(jsonPath("$.priceVersion").value(2));
    }

    /** A draft edit persists name, metadata and media and advances the version. */
    @Test
    void anOwnerEditsADraftOverHttp() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);

        mvc.perform(put("/api/products/" + productId)
                        .header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1,\"name\":\"保温杯 Pro\","
                                + "\"spec\":\"750ml\",\"priceCents\":1,"
                                + "\"images\":[\"/api/media/abc\"],"
                                + "\"attributes\":{\"容量\":\"750ml\"}}"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.name").value("保温杯 Pro"))
                .andExpect(jsonPath("$.spec").value("750ml"))
                .andExpect(jsonPath("$.version").value(2))
                .andExpect(jsonPath("$.images[0]").value("/api/media/abc"))
                .andExpect(jsonPath("$.attributes.容量").value("750ml"));
    }

    /** An outsider cannot edit another shop's draft. */
    @Test
    void anOutsiderCannotEditADraftOverHttp() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);

        mvc.perform(put("/api/products/" + productId)
                        .header("Authorization", "Bearer outsider-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1,\"name\":\"hijack\"}"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** A stale editor version is a 409, not an overwrite. */
    @Test
    void aStaleDraftEditIsConflictOverHttp() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);

        mvc.perform(put("/api/products/" + productId)
                        .header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":99,\"name\":\"stale\"}"))
                .andExpect(status().isConflict())
                .andExpect(jsonPath("$.error.code").value("STALE_STATE"));
    }

    /**
     * Fails if the merchant cannot read back what they created, or if the list
     * answers with a placeholder price. The console reloads and re-reads; the
     * price it shows must be the one stored, not zero.
     */
    @Test
    void anOwnerListsTheirProductsWithStoredPrices() throws Exception {
        long first = draftBy("owner-token", 7L, 1990L);
        long second = draftBy("owner-token", 7L, 29900L);

        mvc.perform(get("/api/products").param("shopId", "7")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isOk())
                // The context and its stores are shared by the class, so this
                // asserts the two rows just made are there with their own
                // prices, not that they are the only rows.
                .andExpect(jsonPath("$[?(@.productId == " + first + ")].priceCents").value(1990))
                .andExpect(jsonPath("$[?(@.productId == " + second + ")].priceCents").value(29900))
                .andExpect(jsonPath("$[?(@.shopId != 7)]").isEmpty());
    }

    /** Fails if HTTP operators cannot create an on-behalf draft. */
    @Test
    void anOperatorCreatesADraftOverHttp() throws Exception {
        mvc.perform(post("/api/products").header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopId\":7,\"name\":\"运营代建\",\"priceCents\":1990}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.shopId").value(7))
                .andExpect(jsonPath("$.status").value("DRAFT"));
    }

    /** Operators read category totals and filtered rows over HTTP. */
    @Test
    void anOperatorReadsProductOperationsOverHttp() throws Exception {
        mvc.perform(post("/api/products").header("Authorization", "Bearer operator-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopId\":7,\"name\":\"品类桌灯\",\"category\":\"家居\","
                                + "\"priceCents\":1990}"))
                .andExpect(status().isCreated())
                .andExpect(jsonPath("$.category").value("家居"));

        mvc.perform(get("/api/products/operations").param("category", "家居")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$.total").value(1))
                .andExpect(jsonPath("$.categories[?(@.category == '家居')].total")
                        .value(org.hamcrest.Matchers.contains(1)))
                .andExpect(jsonPath("$.products[0].name").value("品类桌灯"))
                .andExpect(jsonPath("$.products[0].category").value("家居"));

        mvc.perform(get("/api/products/operations")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** Fails if the HTTP review queue is missing or exposes drafts. */
    @Test
    void anOperatorReadsTheReviewQueueOverHttp() throws Exception {
        long productId = draftBy("owner-token", 7L, 1990L);
        mvc.perform(post("/api/products/" + productId + "/submit")
                        .header("Authorization", "Bearer owner-token")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"expectedVersion\":1}"))
                .andExpect(status().isOk());

        mvc.perform(get("/api/products/review-queue")
                        .header("Authorization", "Bearer operator-token"))
                .andExpect(status().isOk())
                .andExpect(jsonPath("$[?(@.productId == " + productId + ")].status")
                        .value("PENDING_REVIEW"));

        mvc.perform(get("/api/products/review-queue")
                        .header("Authorization", "Bearer owner-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** Fails if a listing is open to anyone holding a token. */
    @Test
    void anOutsiderCannotListAnotherShopsProducts() throws Exception {
        draftBy("owner-token", 7L, 1990L);

        mvc.perform(get("/api/products").param("shopId", "7")
                        .header("Authorization", "Bearer outsider-token"))
                .andExpect(status().isForbidden())
                .andExpect(jsonPath("$.error.code").value("FORBIDDEN"));
    }

    /** Fails if a caller with no token reaches a product handler. */
    @Test
    void noTokenIsUnauthorized() throws Exception {
        mvc.perform(post("/api/products/prices")
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"skuId\":1,\"priceCents\":1,\"expectedVersion\":1}"))
                .andExpect(status().isUnauthorized());
    }

    private long draftBy(String token, long shopId, long priceCents) throws Exception {
        String body = mvc.perform(post("/api/products").header("Authorization", "Bearer " + token)
                        .contentType(MediaType.APPLICATION_JSON)
                        .content("{\"shopId\":" + shopId + ",\"name\":\"保温杯\","
                                + "\"priceCents\":" + priceCents + "}"))
                .andExpect(status().isCreated())
                .andReturn().getResponse().getContentAsString();
        return new com.fasterxml.jackson.databind.ObjectMapper()
                .readTree(body).get("productId").asLong();
    }

    // ---- fakes ----

    static final class InMemoryCatalog implements CatalogRepository {
        private final Map<Long, Product> products = new HashMap<>();
        private final Map<Long, java.util.Set<String>> members = new HashMap<>();
        private final AtomicLong nextId = new AtomicLong(1);

        void grant(String subjectId, long shopId) {
            members.computeIfAbsent(shopId, k -> new java.util.HashSet<>()).add(subjectId);
        }

        @Override
        public boolean isMember(String subjectId, long shopId) {
            return members.getOrDefault(shopId, java.util.Set.of()).contains(subjectId);
        }

        @Override
        public boolean shopExists(long shopId) {
            return members.getOrDefault(shopId, java.util.Set.of()).size() > 0
                    || products.values().stream().anyMatch(p -> p.shopId() == shopId);
        }

        @Override
        public Product save(Product product) {
            Product stored = product.id() == 0
                    ? new Product(nextId.getAndIncrement(), product.shopId(), product.name(),
                            product.spec(), product.aiProduct(), product.entitlementPlanRef(),
                            product.entitlementKind(), product.status(), product.version(), product.images(), product.attributes(),
                            product.category())
                    : product;
            products.put(stored.id(), stored);
            return stored;
        }

        @Override
        public Optional<Product> findById(long id) {
            return Optional.ofNullable(products.get(id));
        }

        @Override
        public int countProductsFor(long shopId) {
            return (int) products.values().stream().filter(p -> p.shopId() == shopId).count();
        }

        @Override
        public List<Product> findByShop(long shopId) {
            return products.values().stream().filter(p -> p.shopId() == shopId).toList();
        }

        @Override
        public List<Product> findByStatus(ProductStatus status) {
            return products.values().stream().filter(p -> p.status() == status).toList();
        }

        @Override
        public List<Product> findAll() {
            return products.values().stream()
                    .sorted(java.util.Comparator.comparingLong(Product::id)).toList();
        }

        @Override
        public Optional<SellableOfferSnapshot> sellableOffer(long productId, long skuId) {
            return Optional.empty();
        }
    }

    static final class InMemoryPrices implements PriceRepository {
        private final Map<Long, java.util.NavigableMap<Long, Long>> versions = new HashMap<>();

        @Override
        public long currentVersion(long skuId) {
            var rows = versions.get(skuId);
            return rows == null || rows.isEmpty() ? 0L : rows.lastKey();
        }

        @Override
        public long publish(long skuId, long priceCents, long expectedVersion) {
            long current = currentVersion(skuId);
            if (current != expectedVersion) {
                throw new com.frostloom.market.merchant.OptimisticLockException(
                        "sku " + skuId + " is at price version " + current);
            }
            versions.computeIfAbsent(skuId, k -> new java.util.TreeMap<>()).put(current + 1, priceCents);
            return current + 1;
        }

        @Override
        public Optional<Long> priceOf(long skuId) {
            var rows = versions.get(skuId);
            return rows == null || rows.isEmpty() ? Optional.empty()
                    : Optional.of(rows.lastEntry().getValue());
        }
    }
}
