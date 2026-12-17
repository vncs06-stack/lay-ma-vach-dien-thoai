package main

import "testing"

func TestChuaChuanNiemPhong(t *testing.T) {
	mk := func(luong, tt string) string {
		return `<span id="TieuDeBangKe">DANH SÁCH <br><span id="lblTrangThaiNiemPhong">` + tt + `</span></span><span class="TextMedium" id="lbl_Luong"><span id="lblLuong">` + luong + `</span></span>`
	}
	bad := "Tờ khai chưa được kiểm tra điều kiện niêm phong"
	good := "Tờ khai không phải niêm phong"
	if !chuaChuanNiemPhong(mk("Xanh", bad)) {
		t.Fatal("luồng xanh + câu chưa chuẩn phải là chưa chuẩn")
	}
	if chuaChuanNiemPhong(mk("Xanh", good)) {
		t.Fatal("đã chuẩn")
	}
	for _, l := range []string{"Vàng", "Đỏ", ""} {
		if chuaChuanNiemPhong(mk(l, bad)) {
			t.Fatal("luồng", l, "không áp dụng")
		}
	}
	if chuaChuanNiemPhong(mk("Xanh", "Tờ khai niêm phong")) {
		t.Fatal("câu khác không áp dụng")
	}
}
