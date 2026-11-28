// Progressive enhancements: upload progress bar, delete confirmations,
// popover focus/dismiss (upload, mkdir, rename), and drag-and-drop move.
// Core upload, rename, mkdir, and delete actions remain functional without JS.
(function () {
    "use strict";

    var popoverSelector = "details.rename-menu, details.toolbar-menu";

    function closeAllPopovers(except) {
        document.querySelectorAll(popoverSelector).forEach(function (d) {
            if (d !== except && d.open) {
                d.removeAttribute("open");
            }
        });
    }

    // Delete confirmation & click-outside dismiss for popovers
    document.addEventListener("click", function (ev) {
        var btn = ev.target.closest("button[data-confirm]");
        if (btn && !window.confirm(btn.getAttribute("data-confirm"))) {
            ev.preventDefault();
            return;
        }

        if (!ev.target.closest(popoverSelector)) {
            closeAllPopovers(null);
        }
    });

    // Escape closes open popovers
    document.addEventListener("keydown", function (ev) {
        if (ev.key === "Escape") {
            closeAllPopovers(null);
        }
    });

    // Keep only one popover open at a time and focus primary input
    document.querySelectorAll(popoverSelector).forEach(function (details) {
        details.addEventListener("toggle", function () {
            if (!details.open) return;
            closeAllPopovers(details);

            var textInput = details.querySelector('input[type="text"]');
            if (!textInput) return;
            textInput.focus();
            if (textInput.name === "new_name") {
                var val = textInput.value;
                var dot = val.lastIndexOf(".");
                if (dot > 0) {
                    textInput.setSelectionRange(0, dot);
                } else {
                    textInput.select();
                }
            }
        });
    });

    // Drag-and-drop move onto subfolder rows, ".." parent row, or breadcrumb links
    var moveForm = document.getElementById("move-form");
    var moveSource = document.getElementById("move-source");
    var moveDest = document.getElementById("move-dest");
    var fileTable = document.querySelector(".file-table");

    if (moveForm && moveSource && moveDest && fileTable) {
        var currentDir = fileTable.getAttribute("data-current-dir") || "";
        var draggedPath = "";
        var draggedIsDir = false;

        function canDrop(targetEl) {
            if (!draggedPath) return false;
            var destDir = targetEl.getAttribute("data-drop-dir");
            if (destDir === null) return false;
            if (destDir === currentDir) return false;
            if (destDir === draggedPath) return false;
            if (draggedIsDir && destDir.indexOf(draggedPath + "/") === 0) return false;
            return true;
        }

        function clearDropHighlights() {
            document.querySelectorAll(".is-drop-target").forEach(function (el) {
                el.classList.remove("is-drop-target");
            });
        }

        document.querySelectorAll('tr[draggable="true"]').forEach(function (row) {
            row.addEventListener("dragstart", function (ev) {
                if (ev.target.closest("input, textarea, details[open], button")) {
                    ev.preventDefault();
                    return;
                }
                draggedPath = row.getAttribute("data-entry-path") || "";
                draggedIsDir = row.getAttribute("data-entry-dir") === "true";
                if (!draggedPath) {
                    ev.preventDefault();
                    return;
                }
                row.classList.add("is-dragging");
                ev.dataTransfer.effectAllowed = "move";
                ev.dataTransfer.setData("text/plain", draggedPath);
            });

            row.addEventListener("dragend", function () {
                row.classList.remove("is-dragging");
                draggedPath = "";
                draggedIsDir = false;
                clearDropHighlights();
            });
        });

        document.querySelectorAll("[data-drop-dir]").forEach(function (targetEl) {
            targetEl.addEventListener("dragover", function (ev) {
                if (!canDrop(targetEl)) return;
                ev.preventDefault();
                ev.dataTransfer.dropEffect = "move";
                targetEl.classList.add("is-drop-target");
            });

            targetEl.addEventListener("dragleave", function (ev) {
                if (!targetEl.contains(ev.relatedTarget)) {
                    targetEl.classList.remove("is-drop-target");
                }
            });

            targetEl.addEventListener("drop", function (ev) {
                if (!canDrop(targetEl)) return;
                ev.preventDefault();
                clearDropHighlights();
                moveSource.value = draggedPath;
                moveDest.value = targetEl.getAttribute("data-drop-dir") || "";
                moveForm.submit();
            });
        });
    }

    // Upload progress bar enhancement
    var form = document.getElementById("upload-form");
    var fileInput = document.getElementById("file-input");
    var submitBtn = document.getElementById("upload-submit");
    var progressWrap = document.getElementById("upload-progress");
    var progressBar = document.getElementById("upload-progress-bar");
    var progressText = document.getElementById("upload-progress-text");

    if (!form || !fileInput || !window.XMLHttpRequest || !window.FormData) {
        return;
    }

    form.addEventListener("submit", function (ev) {
        if (!fileInput.files || fileInput.files.length === 0) {
            return;
        }
        ev.preventDefault();

        var xhr = new XMLHttpRequest();
        var data = new FormData(form);

        progressWrap.hidden = false;
        progressBar.value = 0;
        progressText.textContent = "Uploading...";
        submitBtn.disabled = true;

        xhr.upload.addEventListener("progress", function (e) {
            if (!e.lengthComputable) return;
            var pct = Math.round((e.loaded / e.total) * 100);
            progressBar.value = pct;
            progressText.textContent = pct < 100 ? "Uploading " + pct + "%" : "Saving to repository...";
        });

        xhr.addEventListener("load", function () {
            if (xhr.responseURL) {
                window.location.href = xhr.responseURL;
            } else {
                window.location.reload();
            }
        });

        xhr.addEventListener("error", function () {
            progressText.textContent = "Upload failed due to a network error.";
            submitBtn.disabled = false;
        });

        xhr.open("POST", form.action, true);
        xhr.send(data);
    });
})();
