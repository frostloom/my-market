package com.frostloom.market.core;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.frostloom.market.archfixtures.core.LeakingCoreFixture;
import com.frostloom.market.archfixtures.domain.SpringDomainFixture;
import com.frostloom.market.archfixtures.web.ViolatingController;
import com.frostloom.market.health.HealthController;
import com.tngtech.archunit.core.domain.JavaClasses;
import com.tngtech.archunit.core.importer.ClassFileImporter;
import com.tngtech.archunit.core.importer.ImportOption;
import com.tngtech.archunit.lang.ArchRule;
import com.tngtech.archunit.lang.EvaluationResult;
import org.junit.jupiter.api.Test;

/**
 * The package boundaries the build standard requires, checked on compiled
 * classes rather than on a directory listing.
 *
 * <p>These rules are the kind that a review passes and a compiler does not
 * catch: a controller that reaches into a mapper still compiles, and a domain
 * class that imports a Spring annotation still compiles. ArchUnit turns the
 * boundary into a build failure.
 *
 * <p>Each rule is proven twice. It is evaluated against the production classes
 * — and it is evaluated against a deliberately violating fixture, where it must
 * report a failure. A rule that cannot fail is not a rule; without the fixture
 * half, a typo in a package pattern would pass forever.
 */
class ArchitectureTest {

    private static final String ROOT = "com.frostloom.market";

    /**
     * Production classes. {@code DO_NOT_INCLUDE_TESTS} keeps the fixtures in
     * {@code archfixtures} out of this set, so a fixture can never be the thing
     * a production rule is secretly inspecting.
     */
    private static JavaClasses productionClasses() {
        return new ClassFileImporter()
                .withImportOption(ImportOption.Predefined.DO_NOT_INCLUDE_TESTS)
                .importPackages(ROOT);
    }

    /** A fixture set imported without the test filter, so the rule can see it. */
    private static JavaClasses fixtures(Class<?>... classes) {
        return new ClassFileImporter().importClasses(classes);
    }

    private static ArchRule controllerMapperRule() {
        return com.tngtech.archunit.lang.syntax.ArchRuleDefinition.noClasses()
                .that().haveSimpleNameEndingWith("Controller")
                .should().dependOnClassesThat().haveSimpleNameEndingWith("Mapper")
                .because("a controller must go through an application service, not a mapper");
    }

    private static ArchRule coreTradeRule() {
        return com.tngtech.archunit.lang.syntax.ArchRuleDefinition.noClasses()
                .that().resideInAPackage("..core..")
                .should().dependOnClassesThat().resideInAPackage("..trade..")
                .because("trade depends on core; core must not depend back");
    }

    private static ArchRule domainRule() {
        return com.tngtech.archunit.lang.syntax.ArchRuleDefinition.noClasses()
                .that().resideInAnyPackage("..domain..", "..account..")
                .should().dependOnClassesThat().resideInAnyPackage(
                        "org.springframework..",
                        "org.apache.rocketmq..",
                        "org.mybatis..")
                .because("domain must be usable without a container, a broker or a database");
    }

    private static void assertNoViolations(ArchRule rule, JavaClasses classes, String label) {
        EvaluationResult result = rule.evaluate(classes);
        if (result.hasViolation()) {
            throw new AssertionError(label + " violations:\n" + result.getFailureReport());
        }
    }

    /**
     * A controller talks to an application service, never to a MyBatis mapper.
     * Reaching a mapper from the web layer puts SQL in the request path and
     * makes the transaction boundary a controller concern.
     */
    @Test
    void controllersDoNotDependOnMappers() {
        JavaClasses classes = productionClasses();

        // The rule must inspect a real controller. ArchUnit silently refuses an
        // empty `that()` clause, but the assertion makes the intent explicit.
        assertTrue(
                classes.contain(HealthController.class.getName()),
                "no controller on the classpath: the rule would inspect nothing");

        assertNoViolations(controllerMapperRule(), classes, "controller→mapper");
    }

    @Test
    void controllerMapperRuleCatchesAViolation() {
        assertThrows(
                AssertionError.class,
                () -> controllerMapperRule().check(fixtures(ViolatingController.class)),
                "the controller→mapper rule failed to notice a violating fixture");
    }

    /**
     * Commerce core must not depend on the trade service's implementation.
     * Trade depends on core, and the reverse edge makes the two one module
     * with a cycle.
     */
    @Test
    void commerceCoreDoesNotDependOnTradeImplementation() {
        JavaClasses classes = productionClasses();

        // Core's tests put trade-service on the test classpath precisely so this
        // rule can see both sides; without it the `should()` half is blind.
        assertTrue(
                classes.contain("com.frostloom.market.trade.TradeApplication"),
                "trade-service is not on commerce-core's test classpath: the rule cannot see the far side");

        assertNoViolations(coreTradeRule(), classes, "core→trade");
    }

    @Test
    void coreTradeRuleCatchesAViolation() {
        assertThrows(
                AssertionError.class,
                () -> coreTradeRule().check(fixtures(LeakingCoreFixture.class)),
                "the core→trade rule failed to notice a violating fixture");
    }

    /**
     * Domain classes stay free of Spring and RocketMQ. A domain object that
     * imports a Spring annotation or an MQ producer cannot be tested without a
     * container and cannot be reused by another adapter.
     */
    @Test
    void domainDoesNotDependOnFrameworkOrMq() {
        assertNoViolations(domainRule(), productionClasses(), "domain→framework");
    }

    @Test
    void domainRuleCatchesAViolation() {
        assertThrows(
                AssertionError.class,
                () -> domainRule().check(fixtures(SpringDomainFixture.class)),
                "the domain→framework rule failed to notice a violating fixture");
    }
}
