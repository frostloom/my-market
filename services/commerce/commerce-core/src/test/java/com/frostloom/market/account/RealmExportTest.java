package com.frostloom.market.account;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Set;
import org.junit.jupiter.api.Test;

/**
 * Checks the checked-in Keycloak realm export, not a mock of it.
 *
 * <p>The realm file is what actually starts the local identity provider, so
 * the things that would silently break sign-in are asserted against that file:
 * no credential may be committed with it, and the role set must stay the four
 * platform roles. Shop-level roles are deliberately absent — they are domain
 * data resolved per request, and a role added to the realm would outlive a
 * membership change until the token expired.
 */
class RealmExportTest {

    private static final Path REALM = Path.of(
            System.getProperty("repoRoot", "."),
            "deploy/keycloak/realm/my-market-realm.json");

    private static String realmText() throws IOException {
        return Files.readString(REALM);
    }

    /**
     * A committed secret is a committed credential. Keycloak generates the
     * confidential client's secret on first start; exporting it, or exporting
     * a placeholder that Keycloak would treat as the real value, is a leak.
     */
    @Test
    void realmExportCarriesNoSecret() throws IOException {
        String text = realmText();
        assertFalse(text.contains("\"secret\""),
                "realm export must not carry a client secret field: " + REALM);
        assertFalse(text.contains("${"),
                "realm export must not carry an environment placeholder that Keycloak would use as a literal: " + REALM);
    }

    /** The realm holds exactly the platform roles and nothing shop-specific. */
    @Test
    void realmCarriesOnlyTheFourPlatformRoles() throws IOException {
        Set<String> roles = realmRoleNames(realmText());
        assertEquals(Set.of("customer", "merchant-user", "platform-operator", "admin"), roles,
                "realm roles are the platform roles only; shop roles belong to the domain");
        for (String shopRole : List.of("OWNER", "STAFF", "SHOP_OWNER", "MERCHANT_OWNER")) {
            assertFalse(roles.contains(shopRole),
                    shopRole + " must not be a realm role: removing a member would wait for token expiry");
        }
    }

    /** Customer is the default role, so a new subject can buy without extra grants. */
    @Test
    void customerIsTheDefaultRole() throws IOException {
        String text = realmText();
        int defaultRole = text.indexOf("\"defaultRole\"");
        assertTrue(defaultRole >= 0, "realm must declare a default role");
        // Only the defaultRole object, not the role definitions that follow it.
        int open = text.indexOf('{', defaultRole);
        int close = text.indexOf('}', open);
        assertTrue(open >= 0 && close > open, "defaultRole must be an object");
        String block = text.substring(open, close + 1);
        assertTrue(block.contains("\"name\": \"customer\""),
                "default role must be customer, was: " + block);
        assertFalse(block.contains("\"composite\": true"),
                "the default role must be a plain role, not a composite one");
    }

    /**
     * Privileged roles must be behind TOTP, and plain customers must not be.
     *
     * <p>The realm's role descriptions claim MFA is enforced by the browser
     * flow. That claim is only true if a flow exists, the realm's browserFlow
     * names it, and it conditionally requires OTP for platform-operator and
     * admin. A CONFIGURE_TOTP required action with defaultAction=false is not
     * enforcement: it lets an operator opt in, which is the opposite of a
     * control.
     *
     * <p>A customer must stay out of it. Forcing OTP on every buyer is a
     * different product decision, and silently making it would be as wrong as
     * silently skipping it for admins.
     */
    @Test
    void privilegedRolesRequireOtpAndCustomersDoNot() throws IOException {
        String text = realmText();

        assertTrue(text.contains("\"browserFlow\""), "realm must bind a browser flow");
        assertTrue(text.contains("\"conditional-user-role\""),
                "the browser flow must branch on the user's role");
        assertTrue(text.contains("\"auth-otp-form\""),
                "the browser flow must include an OTP step");

        // The role condition is the whole point: it must name the privileged
        // roles and must not name customer.
        int config = text.indexOf("\"condUserRole\"");
        assertTrue(config >= 0, "the conditional-user-role authenticator needs a role list");
        int valueStart = text.indexOf('"', text.indexOf(':', config));
        int valueEnd = text.indexOf('"', valueStart + 1);
        String roles = text.substring(valueStart + 1, valueEnd);
        assertTrue(roles.contains("platform-operator"),
                "MFA must cover platform-operator, role list was: " + roles);
        assertTrue(roles.contains("admin"),
                "MFA must cover admin, role list was: " + roles);
        assertFalse(roles.contains("customer"),
                "customers must not be forced through OTP, role list was: " + roles);

        // And the OTP step must be REQUIRED, not OPTIONAL/ALTERNATIVE: a
        // conditional sub-flow that may be skipped enforces nothing.
        int otp = text.indexOf("\"auth-otp-form\"");
        int requirement = text.indexOf("\"requirement\"", otp);
        int requirementEnd = text.indexOf('"', text.indexOf('"', requirement + 15) + 1);
        String requirementValue = text.substring(
                text.indexOf('"', text.indexOf(':', requirement)) + 1, requirementEnd);
        assertEquals("REQUIRED", requirementValue,
                "the OTP step must be REQUIRED once the role condition matches");
    }

    /**
     * Reads role names out of the {@code roles.realm} array without a JSON
     * library: the build has none on the test classpath, and adding one just
     * for this would be a dependency the production code does not need.
     */
    private static Set<String> realmRoleNames(String text) {
        int start = text.indexOf("\"roles\"");
        assertTrue(start >= 0, "realm export must declare roles");
        int realmArray = text.indexOf("\"realm\"", start);
        assertTrue(realmArray >= 0, "realm export must declare realm roles");
        int open = text.indexOf('[', realmArray);
        int depth = 0;
        int close = -1;
        for (int i = open; i < text.length(); i++) {
            char c = text.charAt(i);
            if (c == '[') {
                depth++;
            } else if (c == ']') {
                depth--;
                if (depth == 0) {
                    close = i;
                    break;
                }
            }
        }
        assertTrue(close > open, "realm roles array must be well formed");
        String array = text.substring(open + 1, close);

        Set<String> names = new LinkedHashSet<>();
        List<Integer> starts = new ArrayList<>();
        int at = 0;
        while ((at = array.indexOf("\"name\"", at)) >= 0) {
            starts.add(at);
            at += 6;
        }
        for (int i = 0; i < starts.size(); i++) {
            int from = starts.get(i);
            int end = i + 1 < starts.size() ? starts.get(i + 1) : array.length();
            String entry = array.substring(from, end);
            int colon = entry.indexOf(':');
            int quote = entry.indexOf('"', colon);
            int quoteEnd = entry.indexOf('"', quote + 1);
            names.add(entry.substring(quote + 1, quoteEnd));
        }
        return names;
    }
}
