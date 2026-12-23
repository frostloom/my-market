<#import "template.ftl" as layout>
<#import "field.ftl" as field>
<#import "user-profile-commons.ftl" as userProfileCommons>
<#import "register-commons.ftl" as registerCommons>
<#import "password-validation.ftl" as validator>
<@layout.registrationLayout displayMessage=messagesPerField.exists('global') displayRequiredFields=true; section>
    <#if section = "header">
        <#if messageHeader??>
            ${kcSanitize(msg("${messageHeader}"))?no_esc}
        <#else>
            <span class="mm-role-buyer">${msg("registerBuyerTitle")}</span>
            <span class="mm-role-merchant">${msg("registerMerchantTitle")}</span>
        </#if>
    <#elseif section = "form">
        <form id="kc-register-form" class="mm-form" action="${url.registrationAction}" method="post" novalidate="novalidate">
            <div class="mm-form-grid">
                <@userProfileCommons.userProfileFormFields; callback, attribute>
                    <#if callback = "afterField">
                        <#if passwordRequired?? && attribute.name == 'email'>
                            <@field.password name="password" required=true label=msg("password") autocomplete="new-password" />
                            <@field.password name="password-confirm" required=true label=msg("passwordConfirm") autocomplete="new-password" />
                        </#if>
                    </#if>
                </@userProfileCommons.userProfileFormFields>
            </div>

            <@registerCommons.termsAcceptance/>

            <#if recaptchaRequired?? && (recaptchaVisible!false)>
                <div class="mm-field">
                    <div class="g-recaptcha" data-size="compact" data-sitekey="${recaptchaSiteKey}" data-action="${recaptchaAction}"></div>
                </div>
            </#if>

            <#if recaptchaRequired?? && !(recaptchaVisible!false)>
                <script>
                    function onSubmitRecaptcha(token) {
                        document.getElementById("kc-register-form").requestSubmit();
                    }
                </script>
                <div id="kc-form-buttons" class="mm-form-actions">
                    <button class="mm-btn mm-btn-primary mm-btn-block mm-btn-large g-recaptcha"
                            data-sitekey="${recaptchaSiteKey}" data-callback="onSubmitRecaptcha" data-action="${recaptchaAction}" type="submit" id="kc-submit">
                        ${msg("doRegister")}
                    </button>
                </div>
            <#else>
                <div id="kc-form-buttons" class="mm-form-actions">
                    <input class="mm-btn mm-btn-primary mm-btn-block mm-btn-large" type="submit" value="${msg("doRegister")}"/>
                </div>
            </#if>

            <div class="mm-form-footer">
                <span>${msg("alreadyHaveAccount")}<a class="mm-link" href="${url.loginUrl}">${msg("doLogIn")}</a></span>
            </div>
        </form>

        <@validator.templates/>
        <@validator.script field="password"/>
    </#if>
</@layout.registrationLayout>
