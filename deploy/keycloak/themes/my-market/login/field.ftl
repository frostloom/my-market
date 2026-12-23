<#macro group name label error="" required=false>
<div class="mm-field mm-field-${name}">
  <div class="mm-label-row">
    <label for="${name}" class="mm-label">
      <span class="mm-label-text">${label}</span>
      <#if required><span class="mm-required" aria-hidden="true">&#42;</span></#if>
    </label>
  </div>
  <#nested>
  <div id="input-error-container-${name}">
    <#if error?has_content>
      <div class="mm-helper" aria-live="polite">
        <span class="mm-error-text" id="input-error-${name}">${error}</span>
      </div>
    </#if>
  </div>
</div>
</#macro>

<#macro errorIcon error="">
</#macro>

<#macro input name label value="" required=false autocomplete="off" fieldName=name error=kcSanitize(messagesPerField.get(fieldName))?no_esc autofocus=false>
<@group name=name label=label error=error required=required>
  <input id="${name}" name="${name}" value="${value}" type="text" autocomplete="${autocomplete}"
         class="mm-input<#if error?has_content> mm-invalid</#if>"
         <#if autofocus>autofocus</#if>
         <#if autocomplete == "one-time-code">inputmode="numeric"</#if>
         aria-invalid="<#if error?has_content>true<#else>false</#if>"/>
</@group>
</#macro>

<#macro password name label value="" required=false forgotPassword=false fieldName=name error=kcSanitize(messagesPerField.get(fieldName))?no_esc autocomplete="off" autofocus=false>
<@group name=name label=label error=error required=required>
  <div class="mm-password-wrap">
    <input id="${name}" name="${name}" value="${value}" type="password" autocomplete="${autocomplete}"
           class="mm-input<#if error?has_content> mm-invalid</#if>"
           <#if autofocus>autofocus</#if>
           aria-invalid="<#if error?has_content>true<#else>false</#if>"/>
    <button class="mm-eye" type="button" aria-label="${msg('showPassword')}" aria-controls="${name}"
            data-password-toggle data-label-show="${msg('showPassword')}" data-label-hide="${msg('hidePassword')}"
            id="${name}-show-password">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
        <path d="M2.5 12s3.5-6 9.5-6 9.5 6 9.5 6-3.5 6-9.5 6-9.5-6-9.5-6Z" />
        <circle cx="12" cy="12" r="2.6" />
      </svg>
    </button>
  </div>
  <#assign nestedContent><#nested></#assign>
  <#if nestedContent?has_content || forgotPassword>
    <div class="mm-password-meta">
      <#if nestedContent?has_content>${nestedContent}</#if>
      <#if forgotPassword>
        <a class="mm-link" href="${url.loginResetCredentialsUrl}">${msg("doForgotPassword")}</a>
      </#if>
    </div>
  </#if>
</@group>
</#macro>

<#macro clipboard name label ariaLabel=label value="" readonly=true>
<@group name=name label=label>
  <input id="${name}" name="${name}" value="${value}" type="text" class="mm-input mm-readonly" readonly aria-label="${ariaLabel}"/>
</@group>
</#macro>

<#macro checkbox name label value=false required=false>
<div class="mm-check">
  <label for="${name}" class="mm-check-label">
    <input class="mm-check-input" type="checkbox" id="${name}" name="${name}" <#if value>checked</#if>/>
    <span>${label}</span>
    <#if required><span class="mm-required" aria-hidden="true">&#42;</span></#if>
  </label>
</div>
</#macro>
