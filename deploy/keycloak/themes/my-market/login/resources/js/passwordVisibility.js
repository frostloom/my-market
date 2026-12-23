const toggle = (button) => {
    const input = document.getElementById(button.getAttribute('aria-controls'));
    if (!input) return;
    const show = input.type === "password";
    input.type = show ? "text" : "password";
    button.classList.toggle("is-visible", show);
    button.setAttribute("aria-label", show ? button.dataset.labelHide : button.dataset.labelShow);
};

document.querySelectorAll('[data-password-toggle]')
    .forEach(button => button.onclick = () => toggle(button));
