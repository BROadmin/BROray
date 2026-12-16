(function () {
    "use strict";

    if (window.BROrayStaticShellInitialized) {
        return;
    }
    window.BROrayStaticShellInitialized = true;

    var MOBILE_BREAKPOINT = 760;
    var STORAGE_KEY = "broray.sidebar.collapsed";
    var currentPage = document.body.getAttribute("data-page") || "home";
    var app = document.getElementById("app");
    var sidebar = document.getElementById("sidebar");
    var workspace = app && app.querySelector(".app-workspace");
    var collapseButton = document.getElementById("sidebar-collapse");
    var collapseSymbol = document.getElementById("sidebar-collapse-symbol");
    var mobileButton = document.getElementById("mobile-menu-button");
    var backdrop = document.getElementById("sidebar-backdrop");
    var logoutButton = document.getElementById("logout-button");
    var supportButton = document.getElementById("support-button");
    var supportRoot = document.getElementById("support-root");
    var supportDialog = supportRoot && supportRoot.querySelector('[role="dialog"]');
    var supportBackdrop = document.getElementById("support-backdrop");
    var supportClose = document.getElementById("support-close");
    var supportPreviousFocus = null;
    var routesToggle = null;
    var routesSubmenu = null;

    function isRoutesPage(page) {
        return page === "routes" || page === "routes-custom" || page === "routes-import" || page === "routes-domains" || page === "routes-blocking";
    }

    function isMobile() {
        return window.innerWidth <= MOBILE_BREAKPOINT;
    }

    function readCollapsed() {
        try {
            return window.localStorage.getItem(STORAGE_KEY) === "true";
        } catch (error) {
            return false;
        }
    }

    function saveCollapsed(collapsed) {
        try {
            window.localStorage.setItem(STORAGE_KEY, collapsed ? "true" : "false");
        } catch (error) {
            return;
        }
    }

    function setCollapseIcon(name, reversed) {
        if (!collapseSymbol) return;
        collapseSymbol.classList.toggle("is-reversed", Boolean(reversed));
        if (window.BROrayIcons) {
            window.BROrayIcons.mount(collapseSymbol, name);
        } else {
            collapseSymbol.setAttribute("data-icon", name);
        }
    }

    function createRouteSubLink(page, href, label, icon) {
        var link = document.createElement("a");
        var iconNode = document.createElement("span");
        var labelNode = document.createElement("span");

        link.className = "sidebar-route-submenu-link sidebar-link";
        link.href = href;
        link.setAttribute("data-page", page);
        link.setAttribute("title", label);
        iconNode.className = "sidebar-route-submenu-icon";
        iconNode.setAttribute("data-icon", icon);
        iconNode.setAttribute("aria-hidden", "true");
        labelNode.className = "sidebar-route-submenu-label";
        labelNode.textContent = label;
        link.appendChild(iconNode);
        link.appendChild(labelNode);
        return link;
    }

    function setRoutesExpanded(expanded) {
        var group = routesSubmenu ? routesSubmenu.closest(".sidebar-route-group") : null;
        if (!routesSubmenu || !routesToggle || !group) return;
        group.classList.toggle("is-expanded", Boolean(expanded));
        routesSubmenu.hidden = !expanded;
        routesToggle.setAttribute("aria-expanded", expanded ? "true" : "false");
        routesToggle.setAttribute("aria-label", expanded ? "Свернуть подпункты маршрутов" : "Развернуть подпункты маршрутов");
        if (window.BROrayIcons) window.BROrayIcons.mount(routesToggle, "chevron");
    }

    function enhanceRoutesNavigation() {
        var navigation = document.querySelector(".sidebar-navigation");
        var routeLink = navigation && navigation.querySelector('.sidebar-link[data-page="routes"]');
        var group;
        var row;

        if (!navigation || !routeLink || routeLink.closest(".sidebar-route-group")) return;

        group = document.createElement("div");
        group.className = "sidebar-route-group";
        row = document.createElement("div");
        row.className = "sidebar-route-parent-row";
        routeLink.classList.add("sidebar-route-parent-link");

        routesToggle = document.createElement("button");
        routesToggle.type = "button";
        routesToggle.className = "sidebar-route-toggle";
        routesToggle.setAttribute("data-icon", "chevron");
        routesToggle.setAttribute("aria-controls", "sidebar-routes-submenu");

        routesSubmenu = document.createElement("div");
        routesSubmenu.id = "sidebar-routes-submenu";
        routesSubmenu.className = "sidebar-route-submenu";
        routesSubmenu.appendChild(createRouteSubLink("routes", "/routes.html", "Обзор", "status"));
        routesSubmenu.appendChild(createRouteSubLink("routes-custom", "/routes-custom.html", "Свои маршруты", "backup"));
        routesSubmenu.appendChild(createRouteSubLink("routes-import", "/routes-import.html", "Готовые маршруты", "integrations"));
        routesSubmenu.appendChild(createRouteSubLink("routes-domains", "/routes-domains.html", "По доменам и IP", "routes"));
        routesSubmenu.appendChild(createRouteSubLink("routes-blocking", "/routes-blocking.html", "Блокировки", "status"));

        routeLink.parentNode.insertBefore(group, routeLink);
        row.appendChild(routeLink);
        row.appendChild(routesToggle);
        group.appendChild(row);
        group.appendChild(routesSubmenu);

        routesToggle.addEventListener("click", function () {
            setRoutesExpanded(!group.classList.contains("is-expanded"));
        });
        group.addEventListener("mouseenter", function () {
            if (!isMobile() && app && app.classList.contains("sidebar-is-collapsed")) {
                setRoutesExpanded(true);
            }
        });
        group.addEventListener("mouseleave", function () {
            if (!isMobile() && app && app.classList.contains("sidebar-is-collapsed")) {
                setRoutesExpanded(false);
            }
        });
        group.addEventListener("focusin", function () {
            if (!isMobile() && app && app.classList.contains("sidebar-is-collapsed")) {
                setRoutesExpanded(true);
            }
        });
        group.addEventListener("focusout", function (event) {
            if (!isMobile() && app && app.classList.contains("sidebar-is-collapsed") &&
                !group.contains(event.relatedTarget)) {
                setRoutesExpanded(false);
            }
        });

        setRoutesExpanded(isRoutesPage(currentPage));
        if (window.BROrayIcons) window.BROrayIcons.scan(group);
    }

    function activateNavigation() {
        var links = document.querySelectorAll(".sidebar-navigation .sidebar-link");
        var parent = document.querySelector(".sidebar-route-parent-link");
        Array.prototype.forEach.call(links, function (link) {
            var page = link.getAttribute("data-page");
            var active = page === currentPage;
            link.classList.toggle("sidebar-link-active", active);
            if (active) link.setAttribute("aria-current", "page");
            else link.removeAttribute("aria-current");
        });
        if (parent) {
            parent.classList.remove("sidebar-link-active");
            parent.removeAttribute("aria-current");
            parent.classList.toggle("sidebar-route-family-active", isRoutesPage(currentPage));
        }
    }

    function enhancePremiumNavigation() {
        var routes = document.querySelector(".sidebar-route-group");
        if (!routes) return;
        var style = document.createElement("link");
        style.rel = "stylesheet";
        style.href = "/assets/css/premium-domain.css?v=WebUI-3.5.9-c7-premium";
        document.head.appendChild(style);
        var group = document.createElement("div");
        var row = document.createElement("div");
        var submenu = document.createElement("div");
        var parent = document.createElement("button");
        var icon = document.createElement("span");
        var label = document.createElement("span");
        var arrow = document.createElement("span");
        group.className = "sidebar-route-group";
        row.className = "sidebar-route-parent-row";
        submenu.className = "sidebar-route-submenu";
        submenu.id = "sidebar-premium-submenu";
        parent.type = "button";
        parent.className = "sidebar-link sidebar-route-parent-link premium-nav-toggle";
        parent.title = "Premium";
        parent.setAttribute("aria-controls", submenu.id);
        icon.className = "sidebar-link-icon premium-nav-icon";
        icon.setAttribute("aria-hidden", "true");
        label.className = "sidebar-link-label";
        label.textContent = "Premium";
        arrow.className = "premium-nav-arrow";
        arrow.setAttribute("data-icon", "chevron");
        arrow.setAttribute("aria-hidden", "true");
        parent.append(icon, label, arrow);
        row.appendChild(parent);
        submenu.appendChild(createRouteSubLink("premium-domain", "/premium-domain.html", "Проверка домена", "search"));
        submenu.appendChild(createRouteSubLink("premium-ip", "/premium-ip.html", "Проверка IP", "search"));
        group.append(row, submenu);
        routes.after(group);
        function expand(show) {
            submenu.hidden = !show;
            group.classList.toggle("is-expanded", show);
            parent.setAttribute("aria-expanded", String(show));
        }
        parent.addEventListener("click", function () { expand(submenu.hidden); });
        var active = currentPage === "premium-domain" || currentPage === "premium-ip";
        expand(active);
        if (active) parent.classList.add("sidebar-route-family-active");
        if (window.BROrayIcons) window.BROrayIcons.scan(group);
    }

    function setDesktopCollapsed(collapsed) {
        if (!app) return;
        app.classList.toggle("sidebar-is-collapsed", collapsed);
        if (collapseButton) {
            collapseButton.setAttribute("aria-expanded", collapsed ? "false" : "true");
            collapseButton.setAttribute("aria-label", collapsed ? "Развернуть боковое меню" : "Свернуть боковое меню");
        }
        setCollapseIcon("chevron", collapsed);
        if (routesSubmenu) {
            setRoutesExpanded(collapsed ? false : isRoutesPage(currentPage));
        }
        saveCollapsed(collapsed);
    }

    function openMobileMenu() {
        if (!app || !sidebar || !isMobile()) return;
        app.classList.add("sidebar-is-open");
        document.body.classList.add("menu-open");
        if (backdrop) backdrop.hidden = false;
        if (mobileButton) mobileButton.setAttribute("aria-expanded", "true");
        if (collapseButton) collapseButton.setAttribute("aria-label", "Закрыть меню");
        setCollapseIcon("close", false);
        sidebar.inert = false;
        if (collapseButton) collapseButton.focus();
        if (workspace) workspace.inert = true;
    }

    function closeMobileMenu(restoreFocus) {
        if (!app) return;
        var wasOpen = app.classList.contains("sidebar-is-open");
        app.classList.remove("sidebar-is-open");
        document.body.classList.remove("menu-open");
        if (backdrop) backdrop.hidden = true;
        if (mobileButton) mobileButton.setAttribute("aria-expanded", "false");
        if (workspace) workspace.inert = false;
        if (isMobile() && mobileButton && restoreFocus !== false &&
            (wasOpen || (sidebar && sidebar.contains(document.activeElement)))) mobileButton.focus();
        if (sidebar) sidebar.inert = isMobile();
        if (isMobile()) setCollapseIcon("close", false);
    }

    function syncLayout() {
        if (!app) return;
        if (isMobile()) {
            app.classList.remove("sidebar-is-collapsed");
            if (!app.classList.contains("sidebar-is-open")) closeMobileMenu();
            if (isRoutesPage(currentPage)) setRoutesExpanded(true);
            return;
        }
        closeMobileMenu();
        setDesktopCollapsed(readCollapsed());
    }

    function bindShell() {
        if (!app || app.dataset.staticShellBound === "true") return;
        app.dataset.staticShellBound = "true";
        if (collapseButton) collapseButton.addEventListener("click", function () {
            if (isMobile()) closeMobileMenu();
            else setDesktopCollapsed(!app.classList.contains("sidebar-is-collapsed"));
        });
        if (mobileButton) mobileButton.addEventListener("click", function () {
            if (app.classList.contains("sidebar-is-open")) closeMobileMenu();
            else openMobileMenu();
        });
        if (backdrop) {
            backdrop.tabIndex = -1;
            backdrop.addEventListener("click", function () { closeMobileMenu(); });
        }
        document.addEventListener("keydown", function (event) {
            if (supportDialog && !supportRoot.hidden && !supportRoot.inert) {
                if (event.key === "Escape") {
                    event.preventDefault();
                    closeSupport();
                } else {
                    window.BROrayUI.trapDialogTab(event, supportDialog);
                }
                return;
            }
            if (!sidebar || !app.classList.contains("sidebar-is-open")) return;
            if (event.key === "Escape") {
                event.preventDefault();
                closeMobileMenu();
            } else if (event.key === "Tab") {
                var targets = Array.from(sidebar.querySelectorAll("a[href], button:not([disabled])")).filter(function (el) {
                    return el.tabIndex >= 0 && el.getClientRects().length > 0 && getComputedStyle(el).visibility === "visible";
                });
                var index = targets.indexOf(document.activeElement);
                if (targets.length && (index < 0 || (event.shiftKey ? index === 0 : index === targets.length - 1))) {
                    event.preventDefault();
                    targets[event.shiftKey ? targets.length - 1 : 0].focus();
                }
            }
        });
        window.addEventListener("resize", syncLayout);
        syncLayout();
    }

    function openSupport() {
        if (!supportDialog) return;
        supportPreviousFocus = isMobile() && app && app.classList.contains("sidebar-is-open") ? mobileButton : document.activeElement;
        closeMobileMenu(false);
        supportRoot.hidden = false;
        document.body.classList.add("modal-open");
        if (app) app.inert = true;
        if (supportClose) supportClose.focus();
    }

    function closeSupport() {
        if (!supportRoot || supportRoot.hidden) return;
        supportRoot.hidden = true;
        document.body.classList.remove("modal-open");
        if (app) app.inert = false;
        if (supportPreviousFocus && typeof supportPreviousFocus.focus === "function") {
            supportPreviousFocus.focus();
        }
        supportPreviousFocus = null;
    }

    function bindSupport() {
        if (!supportButton || !supportRoot || supportRoot.dataset.staticSupportBound === "true") return;
        supportRoot.dataset.staticSupportBound = "true";
        supportButton.addEventListener("click", openSupport);
        if (supportBackdrop) {
            supportBackdrop.tabIndex = -1;
            supportBackdrop.setAttribute("aria-hidden", "true");
            supportBackdrop.addEventListener("click", closeSupport);
        }
        if (supportClose) supportClose.addEventListener("click", closeSupport);
    }

    function bindLogout() {
        if (!logoutButton || logoutButton.dataset.staticLogoutBound === "true") return;
        logoutButton.dataset.staticLogoutBound = "true";
        logoutButton.addEventListener("click", function () {
            fetch("/api/logout.cgi", {method:"POST", credentials:"same-origin", cache:"no-store", body:"{}", headers:{"Content-Type":"application/json"}}).then(
                function () { window.location.replace("/"); },
                function () { window.location.replace("/"); }
            );
        });
    }

    enhanceRoutesNavigation();
    enhancePremiumNavigation();
    activateNavigation();
    bindShell();
    bindSupport();
    bindLogout();
})();
