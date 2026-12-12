package com.frostloom.market.edge.merchant;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.account.ShopMembership;
import java.sql.SQLException;
import java.util.List;
import org.flywaydb.core.Flyway;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.MySQLContainer;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;

/**
 * Membership administration against the table that authorizes every request.
 *
 * <p>Each test names the production change that would make it fail.
 */
@Testcontainers
class ShopMembershipPersistenceTest {

    @Container
    private static final MySQLContainer<?> MYSQL =
            new MySQLContainer<>("mysql:8.0.40").withDatabaseName("commerce").withUsername("commerce");

    private static JdbcShopMembershipRepository memberships;

    @BeforeAll
    static void migrate() {
        Flyway.configure()
                .dataSource(MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword())
                .locations("classpath:db/migration/core")
                .load()
                .migrate();
        org.springframework.jdbc.datasource.DriverManagerDataSource source =
                new org.springframework.jdbc.datasource.DriverManagerDataSource(
                        MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        memberships = new JdbcShopMembershipRepository(source);
    }

    @BeforeEach
    void clear() throws SQLException {
        try (var connection = java.sql.DriverManager.getConnection(
                MYSQL.getJdbcUrl(), MYSQL.getUsername(), MYSQL.getPassword());
                var statement = connection.createStatement()) {
            statement.execute("DELETE FROM shop_membership");
        }
    }

    /** Fails if the admin roster cannot see the rows it is meant to manage. */
    @Test
    void grantedMembersAreReadBackInSubjectOrder() {
        assertTrue(memberships.grant(new ShopMembership("staff-2", 7L, "STAFF")));
        assertTrue(memberships.grant(new ShopMembership("owner-1", 7L, "OWNER")));

        assertEquals(List.of(
                        new ShopMembership("owner-1", 7L, "OWNER"),
                        new ShopMembership("staff-2", 7L, "STAFF")),
                memberships.forShop(7L));
    }

    /** Fails if an add silently changes an existing member's role. */
    @Test
    void anExistingMembershipIsNotOverwritten() {
        assertTrue(memberships.grant(new ShopMembership("owner-1", 7L, "OWNER")));

        assertFalse(memberships.grant(new ShopMembership("owner-1", 7L, "STAFF")));
        assertEquals("OWNER", memberships.find("owner-1", 7L).orElseThrow().role());
    }

    /** Fails if revoking reports deleted rows that never existed. */
    @Test
    void revokeRemovesExactlyOneExistingMembership() {
        memberships.grant(new ShopMembership("staff-1", 7L, "STAFF"));

        assertTrue(memberships.revoke("staff-1", 7L));
        assertTrue(memberships.find("staff-1", 7L).isEmpty());
        assertFalse(memberships.revoke("staff-1", 7L));
    }
}
