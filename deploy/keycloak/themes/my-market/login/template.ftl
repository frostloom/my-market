<#import "field.ftl" as field>
<#import "footer.ftl" as loginFooter>
<#macro username>
  <#assign label>
    <#if !realm.loginWithEmailAllowed>${msg("username")}<#elseif !realm.registrationEmailAsUsername>${msg("usernameOrEmail")}<#else>${msg("email")}</#if>
  </#assign>
  <@field.group name="username" label=label>
    <div class="mm-input-group">
      <input id="kc-attempted-username" value="${auth.attemptedUsername}" readonly class="mm-input mm-readonly">
      <button id="reset-login" class="mm-reset-login" type="button"
              aria-label="${msg('restartLoginTooltip')}" title="${msg('restartLoginTooltip')}"
              onclick="location.href='${url.loginRestartFlowUrl}'">&#8635;</button>
    </div>
  </@field.group>
</#macro>

<#macro registrationLayout bodyClass="" displayInfo=false displayMessage=true displayRequiredFields=false>
<!DOCTYPE html>
<html class="mm-html" lang="${lang}">
<head>
    <meta charset="utf-8">
    <meta http-equiv="Content-Type" content="text/html; charset=UTF-8" />
    <meta name="color-scheme" content="light">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <meta name="theme-color" content="#ff5000">
    <link rel="icon" href="${url.resourcesPath}/img/favicon.ico" />
    <title><#if pageId == "register">注册账号 - My Market<#elseif pageId == "login">登录 - My Market<#else>${msg("loginTitle", "My Market")}</#if></title>
    <#if pageId == "register" || pageId == "login">
    <script>
      (function () {
        const params = new URLSearchParams(window.location.search);
        let redirectUri = params.get("redirect_uri");
        if (!redirectUri) {
          const raw = params.get("client_data");
          if (raw) {
            try {
              const normalized = raw.replace(/-/g, "+").replace(/_/g, "/");
              const padded = normalized + "=".repeat((4 - normalized.length % 4) % 4);
              redirectUri = JSON.parse(atob(padded)).rU || null;
            } catch (error) {}
          }
        }
        let role = "buyer";
        if (redirectUri) {
          try {
            const url = new URL(redirectUri);
            const app = url.searchParams.get("app");
            if (app === "merchant" || app === "buyer") role = app;
            else if (["5274", "5174", "18094"].includes(url.port)) role = "merchant";
          } catch (error) {}
        }
        document.documentElement.dataset.registerRole = role;
        const themeMeta = document.querySelector('meta[name="theme-color"]');
        if (themeMeta) themeMeta.setAttribute("content", role === "merchant" ? "#125a49" : "#ff5000");
        <#if pageId == "register">
        document.title = role === "merchant" ? "注册商家账号 - My Market" : "注册买家账号 - My Market";
        </#if>
      })();
    </script>
    </#if>
    <#if properties.stylesCommon?has_content>
        <#list properties.stylesCommon?split(' ') as style>
            <link href="${url.resourcesCommonPath}/${style}" rel="stylesheet" />
        </#list>
    </#if>
    <#if properties.styles?has_content>
        <#list properties.styles?split(' ') as style>
            <link href="${url.resourcesPath}/${style}" rel="stylesheet" />
        </#list>
    </#if>
    <script type="importmap">
        {
            "imports": {
                "rfc4648": "${url.resourcesCommonPath}/vendor/rfc4648/rfc4648.js"
            }
        }
    </script>
    <#if properties.scripts?has_content>
        <#list properties.scripts?split(' ') as script>
            <script src="${url.resourcesPath}/${script}" type="text/javascript"></script>
        </#list>
    </#if>
    <#if scripts??>
        <#list scripts as script>
            <script src="${script}" type="text/javascript"></script>
        </#list>
    </#if>
    <script type="module" src="${url.resourcesPath}/js/passwordVisibility.js"></script>
    <script type="module">
        import { startSessionPolling } from "${url.resourcesPath}/js/authChecker.js";
        startSessionPolling("${url.ssoLoginInOtherTabsUrl?no_esc}");
    </script>
    <script type="module">
        document.addEventListener("click", (event) => {
            const link = event.target.closest("a[data-once-link]");
            if (!link) return;
            if (link.getAttribute("aria-disabled") === "true") {
                event.preventDefault();
                return;
            }
            const { disabledClass } = link.dataset;
            if (disabledClass) {
                link.classList.add(...disabledClass.trim().split(/\s+/));
            }
            link.setAttribute("role", "link");
            link.setAttribute("aria-disabled", "true");
        });
    </script>
    <#if authenticationSession??>
        <script type="module">
            import { checkAuthSession } from "${url.resourcesPath}/js/authChecker.js";
            checkAuthSession("${authenticationSession.authSessionIdHash}");
        </script>
    </#if>
    <script>
      const mmRedirectUri = () => {
        const fromQuery = new URLSearchParams(window.location.search).get("redirect_uri");
        if (fromQuery) return fromQuery;
        const form = document.querySelector("#kc-register-form, #kc-form-login");
        if (!form) return null;
        try {
          const action = new URL(form.getAttribute("action") || "", window.location.href);
          const raw = action.searchParams.get("client_data");
          if (!raw) return null;
          const normalized = raw.replace(/-/g, "+").replace(/_/g, "/");
          const padded = normalized + "=".repeat((4 - normalized.length % 4) % 4);
          return JSON.parse(atob(padded)).rU || null;
        } catch (error) {
          return null;
        }
      };
      const mmAppSignupUrl = () => {
        const redirectUri = mmRedirectUri();
        if (!redirectUri) return null;
        try {
          return new URL("/signup", redirectUri).href;
        } catch (error) {
          return null;
        }
      };
      document.addEventListener("click", (event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        const chooser = event.target.closest("[data-mm-register-chooser]");
        const registrationLink = event.target.closest('a[href*="/login-actions/registration"], a[href*="/protocol/openid-connect/registrations"]');
        if (!chooser && !registrationLink) return;
        const target = mmAppSignupUrl();
        if (!target) return;
        event.preventDefault();
        window.location.assign(target);
      });
    </script>
    <script>
      // Workaround for https://bugzilla.mozilla.org/show_bug.cgi?id=1404468
      const isFirefox = true;
    </script>
</head>

<body id="keycloak-bg" class="mm-body ${bodyClass}" data-page-id="login-${pageId}">
<header class="mm-topbar">
  <a class="mm-logo" href="${url.loginUrl}" aria-label="My Market">
    <span class="mm-logo-mark">M</span>
    <span>My Market</span>
  </a>
  <#if pageId == "register">
    <a class="mm-top-link" href="${url.loginUrl}">${msg("doLogIn")}</a>
  <#elseif realm.registrationAllowed && !registrationDisabled??>
    <a class="mm-top-link" href="${url.registrationUrl}">${msg("doRegisterShort")}</a>
  <#else>
    <a class="mm-top-link" href="${url.loginUrl}">${msg("doLogIn")}</a>
  </#if>
</header>

<main class="mm-stage mm-stage-${pageId}">
  <section class="mm-hero" aria-hidden="true">
    <div class="mm-hero-copy">
      <#if pageId == "register">
        <h2 class="mm-role-buyer">好物与 AI 权益<br />一站式购齐</h2>
        <p class="mm-hero-sub mm-role-buyer">商城购物、订单售后与 AI 客服，一个账号全部搞定。</p>
        <h2 class="mm-role-merchant">轻松开店<br />生意尽在掌握</h2>
        <p class="mm-hero-sub mm-role-merchant">店铺申请、商品订单与售后处理，在一个工作台完成。</p>
      <#else>
        <h2 class="mm-role-buyer">欢迎回来<br />继续逛好物</h2>
        <p class="mm-hero-sub mm-role-buyer">登录后继续购物、查看订单与售后，并与 AI 客服对话。</p>
        <h2 class="mm-role-merchant">欢迎回来<br />进入商家工作台</h2>
        <p class="mm-hero-sub mm-role-merchant">登录后进入店铺、商品、订单与售后工作台。</p>
      </#if>
    </div>
    <div class="mm-hero-media">
      <img class="mm-role-buyer" src="${url.resourcesPath}/img/hero.jpg" alt="" />
      <img class="mm-role-merchant" src="${url.resourcesPath}/img/merchant-hero.jpg" alt="" />
    </div>
  </section>

  <section class="mm-panel mm-panel-${pageId}">
    <div class="mm-panel-head">
      <h1 class="mm-title" id="kc-page-title"><#nested "header"></h1>
      <#if pageId == "register">
        <a class="mm-switch-link" href="${url.registrationUrl}" data-mm-register-chooser>切换注册方式</a>
      </#if>
    </div>

    <#if displayRequiredFields>
      <p class="mm-required-note"><span class="mm-required">*</span> ${msg("requiredFields")}</p>
    </#if>

    <#if auth?has_content && auth.showUsername() && !auth.showResetCredentials()>
      <div class="mm-attempted">
        <#nested "show-username">
        <@username />
      </div>
    </#if>

    <#if displayMessage && message?has_content && (message.type != 'warning' || !isAppInitiatedAction??)>
      <div class="mm-alert mm-alert-${(message.type = 'error')?then('error', message.type)}" role="alert">
        <span class="mm-alert-title">${kcSanitize(message.summary)?no_esc}</span>
      </div>
    </#if>

    <#nested "form">

    <#if auth?has_content && auth.showTryAnotherWayLink()>
      <form id="kc-select-try-another-way-form" action="${url.loginAction}" method="post" novalidate="novalidate">
        <input type="hidden" name="tryAnotherWay" value="on"/>
        <a id="try-another-way" href="javascript:document.forms['kc-select-try-another-way-form'].requestSubmit()"
           class="mm-btn mm-btn-secondary mm-btn-block">${kcSanitize(msg("doTryAnotherWay"))?no_esc}</a>
      </form>
    </#if>

    <#nested "socialProviders">

    <#if displayInfo>
      <div id="kc-info" class="mm-info">
        <#nested "info">
      </div>
    </#if>

    <div class="mm-footer"><@loginFooter.content/></div>
  </section>
</main>
<#if pageId == "register">
<script>
(function () {
  const role = document.documentElement.dataset.registerRole === "merchant" ? "merchant" : "buyer";
  const setLabel = (fieldName, text, required) => {
    const field = document.querySelector(".mm-field-" + fieldName);
    if (!field) return;
    const label = field.querySelector(".mm-label");
    if (!label) return;
    label.replaceChildren();
    const textNode = document.createElement("span");
    textNode.className = "mm-label-text";
    textNode.textContent = text;
    label.appendChild(textNode);
    if (required) {
      const star = document.createElement("span");
      star.className = "mm-required";
      star.setAttribute("aria-hidden", "true");
      star.textContent = "*";
      label.appendChild(star);
    }
  };
  const disableField = (fieldName) => {
    const field = document.querySelector(".mm-field-" + fieldName);
    if (!field) return;
    field.hidden = true;
    field.querySelectorAll("input, select, textarea").forEach((input) => {
      input.disabled = true;
      input.required = false;
    });
  };
  const submitButton = document.querySelector('#kc-register-form input[type="submit"], #kc-register-form button[type="submit"]');
  const setSubmitLabel = (label) => {
    if (!submitButton) return;
    if (submitButton.tagName === "INPUT") submitButton.value = label;
    else submitButton.textContent = label;
  };
  if (role === "merchant") {
    disableField("lastName");
    setLabel("firstName", "联系人姓名", true);
    setLabel("shopName", "店铺名称", true);
    setLabel("contactPhone", "联系电话", true);
    setSubmitLabel("立即注册商家账号");
    const shop = document.getElementById("shopName");
    const phone = document.getElementById("contactPhone");
    const contact = document.getElementById("firstName");
    if (contact) contact.placeholder = "请输入联系人姓名";
    if (shop) {
      shop.required = true;
      shop.placeholder = "请输入店铺名称";
      shop.setAttribute("autocomplete", "organization");
    }
    if (phone) {
      phone.required = true;
      phone.placeholder = "请输入 11 位手机号";
      phone.setAttribute("inputmode", "tel");
      phone.setAttribute("autocomplete", "tel");
    }
    const form = document.getElementById("kc-register-form");
    if (form && shop && phone) {
      const showError = (input, message) => {
        input.classList.add("mm-invalid");
        input.setAttribute("aria-invalid", "true");
        const container = document.getElementById("input-error-container-" + input.id);
        if (!container) return;
        container.replaceChildren();
        const helper = document.createElement("div");
        helper.className = "mm-helper";
        const text = document.createElement("span");
        text.className = "mm-error-text";
        text.textContent = message;
        helper.appendChild(text);
        container.appendChild(helper);
      };
      const clearError = (input) => {
        input.classList.remove("mm-invalid");
        input.setAttribute("aria-invalid", "false");
        const container = document.getElementById("input-error-container-" + input.id);
        if (container) container.replaceChildren();
      };
      [shop, phone].forEach((input) => input.addEventListener("input", () => clearError(input)));
      form.addEventListener("submit", (event) => {
        let firstInvalid = null;
        shop.value = shop.value.trim();
        phone.value = phone.value.trim();
        clearError(shop);
        clearError(phone);
        if (!shop.value) {
          showError(shop, "请填写店铺名称");
          firstInvalid = firstInvalid || shop;
        }
        if (!phone.value) {
          showError(phone, "请填写联系电话");
          firstInvalid = firstInvalid || phone;
        } else if (!/^1[3-9]\d{9}$/.test(phone.value)) {
          showError(phone, "请输入 11 位手机号");
          firstInvalid = firstInvalid || phone;
        }
        if (firstInvalid) {
          event.preventDefault();
          firstInvalid.focus();
        }
      });
    }
  } else {
    disableField("lastName");
    disableField("shopName");
    disableField("contactPhone");
    setLabel("firstName", "昵称", true);
    setSubmitLabel("立即注册买家账号");
    const nickname = document.getElementById("firstName");
    if (nickname) nickname.placeholder = "给自己起个昵称";
  }
})();
</script>
</#if>
</body>
</html>
</#macro>
