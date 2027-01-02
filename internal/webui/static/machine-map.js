// 机器地图页面的增强脚本：勾选或取消「新建局域网」时，跟随它的成员建
// 议一起勾选或取消。没有脚本时表单仍可逐条手动勾选；应用接口会在漏勾
// 新建网络时给出中文提示。
(function () {
  "use strict";

  function wireSuggestionDependencies() {
    var creates = document.querySelectorAll("[data-new-network]");
    var inputs = document.querySelectorAll('input[name="suggestion"]');
    var byValue = {};
    inputs.forEach(function (input) {
      byValue[input.value] = input;
    });
    creates.forEach(function (create) {
      create.addEventListener("change", function () {
        var id = create.getAttribute("data-new-network");
        var members = document.querySelectorAll('[data-member-of="' + id + '"]');
        members.forEach(function (member) {
          member.checked = create.checked;
        });
        updateApplyButtons();
      });
    });
    inputs.forEach(function (input) {
      input.addEventListener("change", function () {
        var linked = (input.getAttribute("data-linked") || "").split(/\s+/);
        linked.forEach(function (id) {
          if (!id || !byValue[id]) {
            return;
          }
          byValue[id].checked = input.checked;
        });
        updateApplyButtons();
      });
    });
    updateApplyButtons();
  }

  function updateApplyButtons() {
    var count = 0;
    document.querySelectorAll('input[name="suggestion"]').forEach(function (input) {
      if (input.checked) {
        count++;
      }
    });
    document.querySelectorAll(".map-apply-button").forEach(function (button) {
      button.textContent = "登记勾选的 " + count + " 条";
    });
  }

  // wireRouteHistory 让「两台机器怎么连」在选好两台机器后直接显示上次实
  // 测结果：下拉变化时带参数重新打开同一页。没有脚本时仍可用「测一下」
  // 表单提交。
  function wireRouteHistory() {
    var form = document.querySelector(".map-route form");
    if (!form) {
      return;
    }
    var from = form.querySelector('select[name="from"]');
    var to = form.querySelector('select[name="to"]');
    if (!from || !to) {
      return;
    }
    var navigate = function () {
      if (!to.value) {
        return;
      }
      var query = new URLSearchParams({ from: from.value, to: to.value });
      window.location.search = "?" + query.toString();
    };
    from.addEventListener("change", navigate);
    to.addEventListener("change", navigate);
  }

  function initMachineMap() {
    wireSuggestionDependencies();
    wireRouteHistory();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initMachineMap);
  } else {
    initMachineMap();
  }
})();
