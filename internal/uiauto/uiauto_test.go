package uiauto

import "testing"

func TestParseUINodesAndFindSwitch(t *testing.T) {
	sampleXML := `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>
<hierarchy rotation="0">
  <node index="0" text="USB 调试（安全设置）" resource-id="android:id/title" class="android.widget.TextView" checkable="false" checked="false" clickable="false" enabled="true" bounds="[66,1120][560,1185]" />
  <node index="1" text="" resource-id="android:id/checkbox" class="android.widget.Switch" checkable="true" checked="false" clickable="true" enabled="true" bounds="[880,1115][1014,1190]" />
  <node index="2" text="接受" resource-id="miui:id/button1" class="android.widget.Button" checkable="false" checked="false" clickable="true" enabled="true" bounds="[540,1920][980,2040]" />
</hierarchy>`

	nodes := parseUINodes(sampleXML)
	if len(nodes) != 3 {
		t.Fatalf("expected 3 nodes, got %d", len(nodes))
	}

	target, ok := findNodeByKeyword(nodes, "USB 调试（安全设置）")
	if !ok {
		t.Fatalf("expected to find target switch node")
	}
	if target.CenterX != 313 || target.CenterY != 1152 {
		t.Errorf("unexpected center coordinates: (%d, %d)", target.CenterX, target.CenterY)
	}
	if isSwitchRowAlreadyChecked(nodes, target) {
		t.Errorf("expected switch row to be unchecked")
	}

	// 验证 checked="true" 识别
	nodes[1].Checked = true
	if !isSwitchRowAlreadyChecked(nodes, target) {
		t.Errorf("expected switch row to be recognized as checked")
	}
}

func TestFindUncheckedRiskCheckbox(t *testing.T) {
	sampleXML := `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>
<hierarchy rotation="0">
  <node index="0" text="" resource-id="com.android.packageinstaller:id/cb_risk" class="android.widget.CheckBox" checkable="true" checked="false" clickable="true" enabled="true" bounds="[60,1260][120,1320]" />
  <node index="1" text="我已了解应用的风险检测结果" resource-id="com.android.packageinstaller:id/tv_risk" class="android.widget.TextView" checkable="false" checked="false" clickable="false" enabled="true" bounds="[130,1265][620,1315]" />
  <node index="2" text="继续安装" resource-id="com.android.packageinstaller:id/btn_install" class="android.widget.Button" checkable="false" checked="false" clickable="true" enabled="true" bounds="[180,1360][540,1460]" />
</hierarchy>`

	nodes := parseUINodes(sampleXML)
	kws := []string{"我已了解应用的风险检测结果", "我已了解"}

	cb, ok := findUncheckedRiskCheckbox(nodes, kws)
	if !ok {
		t.Fatalf("expected to find unchecked risk checkbox")
	}
	if cb.CenterX != 90 || cb.CenterY != 1290 {
		t.Errorf("expected checkbox coords (90,1290), got (%d,%d)", cb.CenterX, cb.CenterY)
	}

	// 勾选后不再重复返回
	nodes[0].Checked = true
	if _, ok := findUncheckedRiskCheckbox(nodes, kws); ok {
		t.Errorf("expected already-checked risk checkbox to be skipped")
	}
}
