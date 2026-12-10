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

    /** The realm holds the platform roles and the MFA marker, nothing shop-specific. */
    @Test
    void realmCarriesOnlyThePlatformRoles() throws IOException {
        Set<String> roles = realmRoleNames(realmText());
        // mfa-required is a marker with no permission behind it: it exists so
        // the browser flow's single-role condition can cover more than one
        // role, and nothing authorizes on it.
        assertEquals(Set.of("customer", "merchant-user", "mfa-required", "platform-operator", "admin"),
                roles,
                "realm roles are the platform roles and the MFA marker only; shop roles belong to the domain");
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

        // The role condition is the whole point. It names exactly one role —
        // see mfaRoleConditionIsASingleNameTheRealmDeclares() for why — and
        // that role must not be the one every buyer gets.
        int config = text.indexOf("\"condUserRole\"");
        assertTrue(config >= 0, "the conditional-user-role authenticator needs a role");
        int valueStart = text.indexOf('"', text.indexOf(':', config));
        int valueEnd = text.indexOf('"', valueStart + 1);
        String role = text.substring(valueStart + 1, valueEnd);
        assertFalse(role.isBlank(), "the role condition must name a role");
        assertFalse(role.equals("customer"),
                "customers must not be forced through OTP, role was: " + role);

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

        // And the condition must name a role the realm declares, and one that
        // every privileged role carries.
        JsonNode roleCondition = null;
        for (JsonNode config : root.path("authenticatorConfig")) {
            if (conditionAlias.equals(config.path("alias").asText())) {
                roleCondition = config;
            }
        }
        assertTrue(roleCondition != null,
                "authenticatorConfig \"" + conditionAlias + "\" must be declared");
        String role = roleCondition.path("config").path("condUserRole").asText();
        assertFalse(role.isBlank(), "the role condition must name a role");
        assertFalse(role.equals("customer"),
                "customers must not be forced through OTP, role was: " + role);
    }

    /**
     * The role condition names exactly one role, and it is a role the realm
     * declares.
     *
     * <p>Measured against a live Keycloak 26.4.2: {@code condUserRole} is read
     * as a single role name — {@code KeycloakModelUtils.getRoleFromString} on
     * the whole string — and is never split on commas. The file shipped with
     * {@code "platform-operator,admin"}, which is not a role that exists, so
     * {@code ConditionalRoleAuthenticator.matchCondition} logged
     * "Invalid role name submitted" on every sign-in and returned false. The
     * CONDITIONAL sub-flow was therefore always disabled and <em>no one</em>
     * was ever asked for a second factor, including the operators the MFA
     * branch exists for. The text-level assertion that used to guard this
     * checked {@code contains("platform-operator") && contains("admin")} on the
     * raw string, which the broken comma-joined value satisfies — the test
     * passed while the control was off.
     *
     * <p>Keycloak ANDs the conditions in a sub-flow, so two role conditions
     * would mean "holds both roles", not "holds either". The way to cover two
     * roles is one condition on a composite role that both carry, which is what
     * this asserts: the condition names a declared role, and every privileged
     * role is a composite of it.
     */
    @Test
    void mfaRoleConditionIsASingleNameTheRealmDeclares() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());

        String conditionRole = null;
        for (JsonNode config : root.path("authenticatorConfig")) {
            if ("mfa-role-condition".equals(config.path("alias").asText())) {
                conditionRole = config.path("config").path("condUserRole").asText();
            }
        }
        assertFalse(conditionRole == null || conditionRole.isBlank(),
                "the browser flow's role condition must name a role");
        assertFalse(conditionRole.contains(",") || conditionRole.contains(" "),
                "condUserRole is a single role name; Keycloak never splits it, so \"" + conditionRole
                        + "\" is looked up whole, not found, and the MFA branch is silently disabled"
                        + " for every user");

        JsonNode declared = null;
        for (JsonNode role : root.path("roles").path("realm")) {
            if (conditionRole.equals(role.path("name").asText())) {
                declared = role;
            }
        }
        assertTrue(declared != null,
                "condUserRole \"" + conditionRole + "\" must be a realm role; an unknown name"
                        + " logs 'Invalid role name submitted' and turns MFA off for everyone");

        // Every privileged role must carry the condition role as a composite,
        // or an operator who holds only platform-operator never matches.
        for (String privileged : List.of("platform-operator", "admin")) {
            JsonNode role = null;
            for (JsonNode candidate : root.path("roles").path("realm")) {
                if (privileged.equals(candidate.path("name").asText())) {
                    role = candidate;
                }
            }
            assertTrue(role != null, "the realm must declare the " + privileged + " role");
            boolean carries = false;
            for (JsonNode child : role.path("composites").path("realm")) {
                if (conditionRole.equals(child.asText())) {
                    carries = true;
                }
            }
            assertTrue(carries,
                    privileged + " must be a composite of \"" + conditionRole + "\"; otherwise"
                            + " that role alone does not match the condition and the operator"
                            + " signs in without a second factor");
        }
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
     * The realm asks for the new password before it binds the authenticator.
     *
     * <p>Measured against a live 26.4.2: with {@code CONFIGURE_TOTP} at priority
     * 10 and {@code UPDATE_PASSWORD} at 20, an account carrying both actions
     * lands on "Mobile Authenticator Setup" first, binds the authenticator, and
     * only then is asked to replace the password the administrator chose.
     * Swapping the priorities moves the password change to the front, so the
     * priority is the order, not the array position.
     *
     * <p>The order matters because the account was provisioned with a temporary
     * password that was handed over out of band. Between the operator's first
     * sign-in and their password change that credential is still valid, and
     * whoever else saw it can use it — the second factor does not help when the
     * first one is shared.
     */
    @Test
    void theTemporaryPasswordIsReplacedBeforeTheAuthenticatorIsBound() throws IOException {
        JsonNode root = new ObjectMapper().readTree(realmText());

        int password = -1;
        int totp = -1;
        for (JsonNode action : root.path("requiredActions")) {
            String alias = action.path("alias").asText();
            if ("UPDATE_PASSWORD".equals(alias)) {
                password = action.path("priority").asInt(-1);
            }
            if ("CONFIGURE_TOTP".equals(alias)) {
                totp = action.path("priority").asInt(-1);
            }
        }
        assertTrue(password >= 0, "the realm must register UPDATE_PASSWORD");
        assertTrue(totp >= 0, "the realm must register CONFIGURE_TOTP");
        assertTrue(password < totp,
                "UPDATE_PASSWORD must run before CONFIGURE_TOTP, but its priority is " + password
                        + " and TOTP's is " + totp + "; Keycloak runs the lower priority first, so"
                        + " the operator would bind the authenticator while the administrator-chosen"
                        + " password is still valid");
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
