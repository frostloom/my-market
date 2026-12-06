package com.frostloom.market.security;

import java.util.List;
import org.springframework.boot.autoconfigure.AutoConfiguration;
import org.springframework.boot.autoconfigure.condition.ConditionalOnClass;
import org.springframework.boot.autoconfigure.condition.ConditionalOnWebApplication;
import org.springframework.context.annotation.Bean;
import org.springframework.web.method.support.HandlerMethodArgumentResolver;
import org.springframework.web.servlet.config.annotation.WebMvcConfigurer;

/**
 * Registers {@link PrincipalArgumentResolver} for any web application that puts
 * this module on its classpath.
 *
 * <p>Auto-configured rather than required per service: a controller declaring
 * {@code PrincipalContext} would otherwise need every consumer to remember a
 * {@code WebMvcConfigurer}, and the failure mode of forgetting is a runtime
 * exception on the first request, not a compile error.
 *
 * <p>Conditional on the MVC classes and on a servlet web application. A
 * non-web process (a worker, a test slice) may put the module on its classpath
 * without any handler to serve.
 */
@AutoConfiguration
@ConditionalOnWebApplication(type = ConditionalOnWebApplication.Type.SERVLET)
@ConditionalOnClass(name = "org.springframework.web.servlet.config.annotation.WebMvcConfigurer")
public class SecurityAutoConfiguration implements WebMvcConfigurer {

    private final PrincipalArgumentResolver resolver = new PrincipalArgumentResolver();

    @Override
    public void addArgumentResolvers(List<HandlerMethodArgumentResolver> resolvers) {
        resolvers.add(resolver);
    }

    @Bean
    public PrincipalArgumentResolver principalArgumentResolver() {
        return resolver;
    }
}
