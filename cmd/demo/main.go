// Command demo prints a small order book before and after one trade.
package main

import (
	"fmt"

	"stockexchange/internal/book"
)

var names = map[uint64]string{1: "Ravi", 2: "Sara", 3: "Me"}

func rupees(paise int64) string { return fmt.Sprintf("₹%d.%02d", paise/100, paise%100) }

func show(title string, b *book.Book) {
	fmt.Printf("\n%s\n%s\n", title, "  side   price       qty  who")
	asks := b.Orders(book.Sell)
	for i := len(asks) - 1; i >= 0; i-- {
		fmt.Printf("  SELL   %-10s %4d  %s\n", rupees(asks[i].Price), asks[i].Qty, names[asks[i].Account])
	}
	fmt.Println("  ----------------------------")
	for _, o := range b.Orders(book.Buy) {
		fmt.Printf("  BUY    %-10s %4d  %s\n", rupees(o.Price), o.Qty, names[o.Account])
	}
}

func main() {
	b := book.New()
	b.Submit(book.Incoming{ID: 1, Account: 1, Side: book.Sell, Type: book.Limit, Price: 9800, Qty: 5})
	b.Submit(book.Incoming{ID: 2, Account: 2, Side: book.Sell, Type: book.Limit, Price: 9900, Qty: 10})
	show("Order book before", b)

	fmt.Println("\nI buy 8 and will pay up to ₹100.00")
	res := b.Submit(book.Incoming{ID: 3, Account: 3, Side: book.Buy, Type: book.Limit, Price: 10000, Qty: 8})
	var total int64
	for _, f := range res.Fills {
		fmt.Printf("  %d from %s at %s = %s\n", f.Qty, names[f.MakerAccount], rupees(f.Price), rupees(f.Price*f.Qty))
		total += f.Price * f.Qty
	}
	fmt.Printf("  I pay %s\n", rupees(total))
	show("Order book after", b)
}
