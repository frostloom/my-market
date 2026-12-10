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
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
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
     * The export must be a document Keycloak can actually import, and the
     * browser flow must express the intended branching.
     *
     * <p>Why this exists: the flow below was written so that OTP is required
     * only for privileged roles, but the file that shipped had the OTP step at
     * the top level of the {@code browser} flow (REQUIRED for every customer),
     * pointed at a sub-flow through a misspelled {@code authenticationConfig}
     * key, and the sub-flow was never reachable. Keycloak refused the whole
     * import with "Unrecognized field authenticationConfig", so the identity
     * provider never started; the text-grep assertions in the other tests all
     * passed. These assertions are structural: they walk the flow graph.
     */
    @Test
    void browserFlowBranchesOnRoleAndOnlyPrivilegedUsersGetOtp() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());

        // Keycloak's AuthenticationExecutionExportRepresentation has exactly
        // these fields; a near-miss key fails the import outright.
        Set<String> allowedExecutionKeys = Set.of(
                "authenticator", "authenticatorFlow", "authenticatorConfig",
                "flowAlias", "priority", "requirement", "userSetupAllowed");
        JsonNode flows = root.path("authenticationFlows");
        assertTrue(flows.isArray() && flows.size() > 0, "realm must declare authentication flows");
        for (JsonNode flow : flows) {
            for (JsonNode execution : flow.path("authenticationExecutions")) {
                execution.fieldNames().forEachRemaining(name -> assertTrue(
                        allowedExecutionKeys.contains(name),
                        "unknown key \"" + name + "\" in flow " + flow.path("alias").asText()
                                + ": Keycloak rejects the whole realm export"));
            }
        }

        String browserFlowAlias = root.path("browserFlow").asText();
        JsonNode browser = null;
        for (JsonNode flow : flows) {
            if (browserFlowAlias.equals(flow.path("alias").asText())) {
                browser = flow;
            }
        }
        assertTrue(browser != null, "browserFlow must name a declared flow: " + browserFlowAlias);

        // Exactly one execution may be a conditional sub-flow, and the OTP step
        // must live inside it, not at the top level where it would force OTP on
        // customers. Keycloak links an execution to its sub-flow by
        // `flowAlias` — verified against a real Keycloak 26.4.2 import, which
        // rejects `flowId` and `authenticationConfig` as unknown fields.
        JsonNode conditional = null;
        for (JsonNode execution : browser.path("authenticationExecutions")) {
            String authenticator = execution.path("authenticator").asText();
            assertFalse("auth-otp-form".equals(authenticator),
                    "OTP at the top level of the browser flow is REQUIRED for every user, "
                            + "including customers");
            if (execution.path("authenticatorFlow").asBoolean(false)) {
                assertTrue(conditional == null, "at most one conditional sub-flow in the browser flow");
                conditional = execution;
            }
        }
        assertTrue(conditional != null, "the browser flow must branch on the user's role");
        assertEquals("CONDITIONAL", conditional.path("requirement").asText(),
                "a role-conditioned sub-flow must be CONDITIONAL; REQUIRED would force it on everyone");

        String subFlowAlias = conditional.path("flowAlias").asText();
        assertFalse(subFlowAlias.isEmpty(),
                "the conditional execution must name its sub-flow through flowAlias");
        JsonNode subFlow = null;
        for (JsonNode flow : flows) {
            if (subFlowAlias.equals(flow.path("alias").asText())) {
                subFlow = flow;
            }
        }
        assertTrue(subFlow != null,
                "flowAlias \"" + subFlowAlias + "\" must name a declared sub-flow");

        boolean otpInSubFlow = false;
        String conditionAlias = null;
        for (JsonNode execution : subFlow.path("authenticationExecutions")) {
            String authenticator = execution.path("authenticator").asText();
            if ("auth-otp-form".equals(authenticator)) {
                assertEquals("REQUIRED", execution.path("requirement").asText(),
                        "the OTP step must be REQUIRED once the role condition matches");
                otpInSubFlow = true;
            }
            if ("conditional-user-role".equals(authenticator)) {
                conditionAlias = execution.path("authenticatorConfig").asText();
            }
        }
        assertTrue(otpInSubFlow, "the conditional sub-flow must contain the OTP step");
        assertFalse(conditionAlias == null || conditionAlias.isEmpty(),
                "the sub-flow must contain the role condition and name its authenticatorConfig");

        // And the condition itself must list the privileged roles and only them.
        JsonNode roleCondition = null;
        for (JsonNode config : root.path("authenticatorConfig")) {
            if (conditionAlias.equals(config.path("alias").asText())) {
                roleCondition = config;
            }
        }
        assertTrue(roleCondition != null,
                "authenticatorConfig \"" + conditionAlias + "\" must be declared");
        String roles = roleCondition.path("config").path("condUserRole").asText();
        assertTrue(roles.contains("platform-operator") && roles.contains("admin"),
                "MFA must cover platform-operator and admin, was: " + roles);
        assertFalse(roles.contains("customer"),
                "customers must not be forced through OTP, was: " + roles);
    }

    /**
     * Self-registration is open, and the accounts it creates are not
     * unpoliced.
     *
     * <p>Until registration was enabled, every account came from the admin
     * console, so the realm could carry no password policy without anyone
     * noticing. Turning registration on changes who chooses the password: a
     * buyer, on a form, with no administrator between them and the account.
     * The policy is what keeps "1" from being a valid credential, and it is
     * asserted here because the realm file is what actually starts the
     * provider.
     *
     * <p>The default role is checked by {@link #customerIsTheDefaultRole()};
     * together they say a new buyer gets a customer token and nothing more.
     */
    @Test
    void registrationIsOpenAndPoliciesItsPasswords() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());

        assertTrue(root.path("registrationAllowed").asBoolean(false),
                "registration must be allowed: without it the only way an account exists"
                        + " is an administrator creating it in the console");

        String policy = root.path("passwordPolicy").asText("");
        assertTrue(policy.contains("length("),
                "an open registration form needs a password length rule, policy was: " + policy);
        assertFalse(policy.contains("length(1)"),
                "a length rule of 1 is the absence of a length rule: " + policy);
    }

    /**
     * Password recovery needs the action Keycloak runs when a reset link opens.
     *
     * <p>Measured against a live Keycloak 26.4.2 importing this file: the realm
     * declared {@code requiredActions} with one entry ({@code CONFIGURE_TOTP}),
     * and an import treats that array as the complete set. {@code UPDATE_PASSWORD}
     * — the action the reset email's link runs — was therefore not registered,
     * so opening a valid, unexpired reset link consumed the token, found no
     * action to perform, and rendered "Your account has been updated" while the
     * password stayed exactly as it was. A buyer who forgot their password is
     * told it worked and still cannot sign in.
     *
     * <p>That is worse than having no recovery at all, so the requirement is
     * asserted here: with {@code resetPasswordAllowed} on, the realm must also
     * enable {@code UPDATE_PASSWORD}. {@code CONFIGURE_TOTP} is checked because
     * the MFA flow in this realm depends on it.
     */
    @Test
    void passwordRecoveryHasTheActionItDependsOn() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());

        assertTrue(root.path("resetPasswordAllowed").asBoolean(false),
                "the gate offers a password reset, so the realm must allow one");

        Set<String> enabled = new LinkedHashSet<>();
        for (JsonNode action : root.path("requiredActions")) {
            if (action.path("enabled").asBoolean(true)) {
                enabled.add(action.path("alias").asText());
            }
        }

        assertTrue(enabled.contains("UPDATE_PASSWORD"),
                "an import treats requiredActions as the complete list, so leaving UPDATE_PASSWORD"
                        + " out silently disables the reset link: it consumes the token and says"
                        + " the account was updated while the password is unchanged. Enabled: " + enabled);
        assertTrue(enabled.contains("CONFIGURE_TOTP"),
                "the browser flow's MFA branch runs CONFIGURE_TOTP; without it a privileged"
                        + " operator cannot enrol an authenticator. Enabled: " + enabled);
    }

    /**
     * The realm can actually send the reset email.
     *
     * <p>{@link #passwordRecoveryHasTheActionItDependsOn()} makes the reset link
     * work; this makes the link arrive. Without an SMTP server Keycloak accepts
     * the reset request, renders "You should receive an email shortly" to the
     * buyer, and throws on the send with nothing in the browser to say so —
     * measured against 26.4.2 with no {@code smtpServer} configured.
     *
     * <p>Keycloak's SMTP settings are a realm attribute, not a CLI or
     * environment option (setting {@code KC_SPI_EMAIL_SMTP_*} has no effect),
     * so the only place a deployment can get one is this file or the admin API.
     * The dev realm points at the local mail sink the compose stacks run; a
     * shared environment overrides it in the console, which the runbook covers.
     */
    @Test
    void theRealmHasAnSmtpServerToSendRecoveryMailThrough() throws IOException {
        JsonNode smtp = new ObjectMapper().readTree(realmText()).path("smtpServer");

        assertTrue(smtp.isObject() && smtp.size() > 0,
                "resetPasswordAllowed is on, so the realm needs an smtpServer;"
                        + " without one the buyer is told to check an inbox nothing was sent to");
        assertFalse(smtp.path("host").asText("").isBlank(),
                "smtpServer needs a host");
        assertFalse(smtp.path("port").asText("").isBlank(),
                "smtpServer needs a port");
        assertTrue(smtp.path("from").asText("").contains("@"),
                "smtpServer needs a From address the receiving side will accept");
    }

    /**
     * The policy must not include a rule Keycloak's sign-up form cannot report.
     *
     * <p>Measured against a live Keycloak 26.4.2 importing this file: with
     * {@code notEmail} in the policy, registering with a password equal to the
     * email address returns a 302 carrying a code — the page signs the buyer in
     * — but the user is stored with {@code requiredActions=[UPDATE_PASSWORD]}
     * and no credentials at all. Every later sign-in then answers "Invalid
     * username or password" and there is nothing the buyer can do about it.
     * The same registration without {@code notEmail} stores the password
     * normally; {@code length} and {@code notUsername} both render their
     * refusals on the form.
     *
     * <p>So the rule is not "the realm should be strict" — it is that a rule
     * which silently drops the credential is worse than no rule: the account
     * exists, the login page accepts the address, and nothing explains it.
     */
    @Test
    void thePasswordPolicyAvoidsTheRuleRegistrationCannotReport() throws IOException {
        String policy = new ObjectMapper().readTree(realmText()).path("passwordPolicy").asText("");
        assertFalse(policy.contains("notEmail"),
                "notEmail makes a sign-up whose password equals the email store no credential"
                        + " and still return a code; the buyer can never sign in again. Policy was: " + policy);
    }

    /**
     * The export must carry no field Keycloak will refuse to read.
     *
     * <p>Written after a real failure: a rationale was added to the file as
     * {@code "_comment_passwordPolicy"} — JSON has no comments, and that is the
     * usual workaround. Keycloak's import is strict
     * ({@code FAIL_ON_UNKNOWN_PROPERTIES}), so it rejected the whole realm with
     * "Unrecognized field", the identity provider never started, and every
     * service that verifies against it came up unable to authenticate anyone.
     *
     * <p>The check is the shape of the mistake, not a copy of Keycloak's field
     * list: a leading underscore is the comment convention this format does not
     * support, and nothing Keycloak defines starts with one.
     */
    @Test
    void realmExportCarriesNoCommentPseudoFields() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());
        List<String> offenders = new ArrayList<>();
        root.fieldNames().forEachRemaining(name -> {
            if (name.startsWith("_")) {
                offenders.add(name);
            }
        });
        assertTrue(offenders.isEmpty(),
                "these top-level fields start with '_', which Keycloak rejects with"
                        + " 'Unrecognized field' and refuses the whole import: " + offenders
                        + "; put the rationale in the runbook or a test comment instead");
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
