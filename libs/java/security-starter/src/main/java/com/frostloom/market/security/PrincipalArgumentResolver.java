package com.frostloom.market.security;

import java.util.Map;
import org.springframework.core.MethodParameter;
import org.springframework.security.authentication.AnonymousAuthenticationToken;
import org.springframework.security.core.Authentication;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.web.bind.support.WebDataBinderFactory;
import org.springframework.web.context.request.NativeWebRequest;
import org.springframework.web.method.support.HandlerMethodArgumentResolver;
import org.springframework.web.method.support.ModelAndViewContainer;

/**
 * Injects the verified caller into a controller method.
 *
 * <p>A handler declares {@code PrincipalContext} and never touches the security
 * context itself; this resolver is the single place that decides what a handler
 * may act as.
 *
 * <p>It reads the principal the JWT converter stored in the authentication's
 * details when a verified token is present. A request with no token (or with
 * Spring's anonymous authentication) acts as {@link PrincipalContext#local()}
 * so the local UI works without signing in.
 */
public final class PrincipalArgumentResolver implements HandlerMethodArgumentResolver {

    /** The key the converter stores the principal under. */
    public static final String DETAIL_KEY = "principal";

    @Override
    public boolean supportsParameter(MethodParameter parameter) {
        return PrincipalContext.class.equals(parameter.getParameterType());
    }

    @Override
    public Object resolveArgument(MethodParameter parameter, ModelAndViewContainer mavContainer,
            NativeWebRequest webRequest, WebDataBinderFactory binderFactory) {
        Authentication authentication = SecurityContextHolder.getContext().getAuthentication();
        if (authentication == null || authentication instanceof AnonymousAuthenticationToken) {
            return PrincipalContext.local();
        }
        if (!(authentication.getDetails() instanceof Map<?, ?> details)
                || !(details.get(DETAIL_KEY) instanceof PrincipalContext principal)) {
            return PrincipalContext.local();
        }
        return principal;
    }
}
