package com.frostloom.market.edge.account;

import com.frostloom.market.account.CustomerAccountRepository;
import com.frostloom.market.customer.JdbcCustomerAccountRepository;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
public class CustomerAccountConfiguration {

    @Bean
    public CustomerAccountRepository customerAccountRepository(DataSource dataSource) {
        return new JdbcCustomerAccountRepository(dataSource);
    }
}
