(function () {
    "use strict";

    const {hostname, protocol, port} = window.location;
    if (protocol === "http:" && !port && hostname.endsWith(".keenetic.link")) {
        window.location.replace(`https://${hostname}/`);
        return;
    }

    const form = document.getElementById("login-form");
    const loginInput = document.getElementById("login");
    const passwordInput = document.getElementById("password");
    const submitButton = document.getElementById("login-submit");
    const errorBox = document.getElementById("login-error");
    const passwordToggle =
        document.getElementById("password-toggle");
    let userSubmitted = false;

    function setLoading(loading) {
        submitButton.disabled = loading;
        loginInput.disabled = loading;
        passwordInput.disabled = loading;
        submitButton.classList.toggle("is-loading", loading);
    }

    function showError(message) {
        errorBox.textContent = message;
        errorBox.hidden = false;
    }

    function clearError() {
        errorBox.textContent = "";
        errorBox.hidden = true;
        delete errorBox.dataset.errorCode;
        delete errorBox.dataset.httpStatus;
    }

    function authenticated(session) {
        return session && session.ok === true && session.authenticated === true;
    }

    async function confirmSession(user) {
        let session;
        try {
            session = await BROrayUI.apiRequest("/api/session.cgi", {method: "GET"});
        } catch (error) {
            if (error.status !== 401) throw error;
        }
        if (!authenticated(session) || (typeof user === "string" && session.user !== user)) {
            const error = new Error("Не удалось открыть сессию. Проверьте, разрешены ли файлы cookie для этого адреса, и повторите вход.");
            error.code = "LOGIN_SESSION_UNCONFIRMED";
            throw error;
        }
    }

    passwordToggle.addEventListener("click", function () {
        const isPassword =
            passwordInput.type === "password";

        passwordInput.type =
            isPassword ? "text" : "password";

        passwordToggle.setAttribute(
            "aria-label",
            isPassword ? "Скрыть пароль" : "Показать пароль"
        );
        passwordToggle.setAttribute(
            "title",
            isPassword ? "Скрыть пароль" : "Показать пароль"
        );
    });

    form.addEventListener("submit", async function (event) {
        event.preventDefault();
        if (submitButton.disabled) return;
        userSubmitted = true;
        clearError();

        const login = loginInput.value.trim();
        const password = passwordInput.value;

        if (!login || !password) {
            showError("Введите логин и пароль.");
            return;
        }

        setLoading(true);

        try {
            const result = await BROrayUI.apiRequest(
                "/api/login.cgi",
                {
                    method: "POST",
                    body: {
                        login: login,
                        password: password,
                        secureCookie: window.location.protocol === "https:"
                    }
                }
            );

            if (!result || result.ok !== true) {
                const error = new Error(result && typeof result.message === "string" && result.message.trim()
                    ? result.message : "Сервер не подтвердил вход. Повторите попытку.");
                error.code = result && typeof result.error === "string" ? result.error : "LOGIN_RESPONSE_INVALID";
                throw error;
            }
            passwordInput.value = "";
            await confirmSession(result.user);
            window.location.replace("/home.html");
        } catch (error) {
            passwordInput.value = "";

            // Diagnostic metadata contains only a bounded code/status, never
            // the response body, credentials or authentication proof.
            if (typeof error.code === "string" && /^[A-Z0-9_]{1,80}$/.test(error.code)) {
                errorBox.dataset.errorCode = error.code;
            }
            if (Number.isInteger(error.status)) {
                errorBox.dataset.httpStatus = String(error.status);
            }

            showError(
                error.message ||
                "Не удалось выполнить вход."
            );
        } finally {
            setLoading(false);
            if (!errorBox.hidden) passwordInput.focus();
        }
    });

    BROrayUI.apiRequest("/api/session.cgi", {
        method: "GET"
    })
        .then(function (session) {
            if (!userSubmitted && authenticated(session)) {
                window.location.replace("/home.html");
            }
        })
        .catch(function () {
            if (!userSubmitted) loginInput.focus();
        });
})();
