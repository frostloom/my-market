package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.MerchantApplicationRepository;
import com.frostloom.market.merchant.MerchantApplicationService;
import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.merchant.ShopMembershipService;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.jdbc.datasource.DriverManagerDataSource;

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

    @Bean
    public DataSource dataSource(
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.url}") String url,
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.username:}") String username,
            @org.springframework.beans.factory.annotation.Value("${spring.datasource.password:}") String password) {
        DriverManagerDataSource source = new DriverManagerDataSource(url, username, password);
        source.setDriverClassName("com.mysql.cj.jdbc.Driver");
        return source;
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
}
