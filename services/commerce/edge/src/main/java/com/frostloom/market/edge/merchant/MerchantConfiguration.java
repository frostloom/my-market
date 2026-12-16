package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.ShopMembershipAdminService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * Wires the onboarding application services into the Edge context.
 *
 * <p>The services are plain classes in commerce-core, not annotated components:
 * keeping the framework out of them is what lets their rules be unit-tested
 * without a container. The wiring lives here, in the adapter that has one.
 *
 * <p>The datasource is created only when {@code spring.datasource.url} is set.
 * Boot's own auto-configuration would refuse to start without one, and a
 * service that crash-loops never gets to answer its readiness probe; this way
 * the process boots, readiness reports DOWN naming the missing key, and the
 * onboarding beans simply are not there until a database is.
 *
 * <p>Whether an actor is a platform operator is decided from the verified
 * principal's realm roles by the controller, which is the only layer that has
 * the principal. The service receives that decision as an {@code Actor}; it
 * never reads a request field to make it.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class MerchantConfiguration {

    /**
     * A pooled datasource, built lazily.
     *
     * <p>It was a {@code DriverManagerDataSource}, which opens a connection per
     * {@code getConnection()} and closes it again. The edge reads the catalog on
     * every page and the membership table on every request, so each of those
     * paid a TCP connect, a handshake and an auth round trip; the trade service
     * measured five connections for one cart read, and at 200 ms of link latency
     * that turned a 15 ms read into 6 s.
     *
     * <p>Hikari does not dial at construction, which is what keeps the edge
     * bootable with MySQL down: it reports itself not-ready instead of
     * crash-looping.
     */
    @Bean
    public DataSource dataSource(
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.url}") String url,
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.username:}") String username,
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.password:}") String password) {
        com.zaxxer.hikari.HikariConfig config = new com.zaxxer.hikari.HikariConfig();
        config.setJdbcUrl(url);
        config.setUsername(username);
        config.setPassword(password);
        config.setDriverClassName("com.mysql.cj.jdbc.Driver");
        config.setMaximumPoolSize(10);
        config.setMinimumIdle(1);
        config.setConnectionTimeout(2_000);
        config.setInitializationFailTimeout(-1);
        config.setPoolName("commerce-edge");
        return new com.zaxxer.hikari.HikariDataSource(config);
    }

    @Bean
    @ConditionalOnBean(DataSource.class)
    public MerchantApplicationRepository merchantApplicationRepository(DataSource dataSource) {
        return new JdbcMerchantApplicationRepository(dataSource);
    }

    @Bean
    @ConditionalOnBean(MerchantApplicationRepository.class)
    public MerchantApplicationService merchantApplicationService(MerchantApplicationRepository applications) {
        return new MerchantApplicationService(applications);
    }

    @Bean
    @ConditionalOnBean(DataSource.class)
    public ShopMembershipRepository shopMembershipRepository(DataSource dataSource) {
        return new JdbcShopMembershipRepository(dataSource);
    }

    @Bean
    @ConditionalOnBean(ShopMembershipRepository.class)
    public ShopMembershipService shopMembershipService(ShopMembershipRepository memberships) {
        return new ShopMembershipService(memberships);
    }

    @Bean
    @ConditionalOnBean(ShopMembershipService.class)
    public ShopMembershipAdminService shopMembershipAdminService(
            ShopMembershipService authority, ShopMembershipRepository memberships,
            com.frostloom.market.governance.AuditTrail audit) {
        return new ShopMembershipAdminService(authority, memberships, audit);
    }

    /**
     * The AI workspace authority.
     *
     * <p>The edge process owns the {@code commerce} account and the core tables,
     * so this is the only writer of a subject's workspace membership. Trade
     * reads the same table under its cross-authority read grant.
     */
    @Bean
    @ConditionalOnBean(DataSource.class)
    public com.frostloom.market.edge.account.JdbcWorkspaceMembershipStore workspaceMembershipStore(
            DataSource dataSource) {
        return new com.frostloom.market.edge.account.JdbcWorkspaceMembershipStore(dataSource);
    }

    /**
     * The client that asks Billing whether a subject may map a workspace.
     *
     * <p>A blank URL or token leaves the client unconfigured; mapping writes
     * then fail closed with 503 instead of trusting an unverified workspace id.
     */
    @Bean
    public com.frostloom.market.account.BillingWorkspaceClient billingWorkspaceClient(
            @org.springframework.beans.factory.annotation.Value("${commerce.billing.admin-url:}") String adminUrl,
            @org.springframework.beans.factory.annotation.Value("${commerce.billing.control-token:}") String controlToken) {
        return new com.frostloom.market.account.BillingWorkspaceClient(adminUrl, controlToken);
    }
}
