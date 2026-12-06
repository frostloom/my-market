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
 * details, and nothing else — not a request header, not a body field. A request
 * with no verified principal, or with Spring's anonymous authentication, is
 * refused rather than given a made-up subject: the whole point of verifying a
 * token is that the caller is identified, and a handler that runs without one
 * would act as nobody in particular.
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
            throw new IllegalStateException(
                    "no verified principal on this request; a handler cannot act as nobody");
        }
        if (!(authentication.getDetails() instanceof Map<?, ?> details)
                || !(details.get(DETAIL_KEY) instanceof PrincipalContext principal)) {
            throw new IllegalStateException(
                    "the authentication carries no PrincipalContext; the JWT converter must set it");
        }
        return principal;
    }
}
