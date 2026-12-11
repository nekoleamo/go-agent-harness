// xlsx_number.go:Excel 数值单元格的**保真渲染**(P3-3a)。
//
// 旧实现拿 strconv.ParseFloat(raw, 64) 再格式化,两类值必然走样:
//   - 19 位数字/长整数(订单号、银行账号):float64 只有 53 位有效位,尾数被抹成 0;
//   - 长小数(单价、汇率):FormatFloat(f,6) 只留 6 位小数,后面全丢。
//
// 对账场景下这两种"看起来对、差一分钱"的错最贵 —— 所以数值一律**按十进制字符串保真渲染**:
// 用 math/big.Rat 精确承载(不引第三方 decimal,便携红线),渲染时只做两件事:去尾零、
// 把科学计数展开成普通十进制。绝不四舍五入、绝不经 float64(日期序列号除外,见下)。
package hostdocview

import (
	"math/big"
	"strings"
)

// decimalRat 把 Excel 的 <v> 文本精确解析成有理数;ok=false 表示它不是数值(调用方原样返回)。
//
// big.Rat.SetString 接受 "12"、"12.5"、"-0.001"、"1.5e18",十进制字面量在有理数里就是精确值。
func decimalRat(raw string) (*big.Rat, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	// Excel 偶尔写 "1,234"(罕见但存在):去掉千分位再解析。
	if strings.Contains(s, ",") {
		s = strings.ReplaceAll(s, ",", "")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, false
	}
	return r, true
}

// renderDecimal 有理数 → 十进制字符串(精确;去尾零;不截断有效位)。
//
// 分母不是 2/5 的幂时(理论上不该出现:输入都是十进制字面量)保留 15 位 —— 这是
// "不丢数据"与"别输出一屏数字"之间的折中,只在非十进制输入时才会走到。
func renderDecimal(r *big.Rat) string {
	if r == nil {
		return ""
	}
	if r.IsInt() {
		return r.Num().String()
	}
	den := new(big.Int).Set(r.Denom())
	twos, fives := 0, 0
	for den.Bit(0) == 0 {
		den.Rsh(den, 1)
		twos++
	}
	five := big.NewInt(5)
	for {
		q, rem := new(big.Int).QuoRem(den, five, new(big.Int))
		if rem.Sign() != 0 {
			break
		}
		den = q
		fives++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return trimDecimals(r.FloatString(15))
	}
	scale := twos
	if fives > scale {
		scale = fives
	}
	if scale > 400 { // 病态输入(指数极大):退到 15 位,不生成 400 位小数
		return trimDecimals(r.FloatString(15))
	}
	return trimDecimals(r.FloatString(scale))
}

// trimDecimals 去掉小数部分的尾零(以及随之孤立的点)。
func trimDecimals(s string) string {
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

// ratToFloat 把有理数转成 float64。**只用于日期序列号**:日期量级(数万)下 float64 足够,
// 且 excelSerialToTime 本身按秒取整 —— 数值单元格一律走 renderDecimal,不经这里。
func ratToFloat(r *big.Rat) float64 {
	if r == nil {
		return 0
	}
	f, _ := r.Float64()
	return f
}

// percentRat 百分比:精确乘 100 后**固定 2 位小数**展示(百分比本身是展示值,
// 保留既有口径 12.50% —— 不在这里去尾零,否则同列两行的位数会不一样)。
func percentRat(r *big.Rat) string {
	if r == nil {
		return ""
	}
	v := new(big.Rat).Mul(r, big.NewRat(100, 1))
	return v.FloatString(2)
}
