package main

import (
	"encoding/json"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/playwright-community/playwright-go"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Proxy            string            `yaml:"proxy"`
	City             string            `yaml:"city"`
	Address          string            `yaml:"address"`
	Categories       map[string]string `yaml:"categories"`
	Output           string            `yaml:"output"`
	DebugScreenshots bool              `yaml:"debug_screenshots"`
	Headless         bool              `yaml:"headless"`
}

type Category struct {
	Name string
	URL  string
}

type Product struct {
	Category string `json:"category"`
	Name     string `json:"name"`
	Price    string `json:"price"`
}

func main() {
	cfg := loadConfig("config.yaml")

	categories := make([]Category, 0, len(cfg.Categories))
	for name, url := range cfg.Categories {
		categories = append(categories, Category{
			Name: name,
			URL:  url,
		})
	}

	sort.Slice(categories, func(i, j int) bool {
		return categories[i].Name < categories[j].Name
	})

	pw, err := playwright.Run()
	if err != nil {
		log.Fatal(err)
	}
	defer pw.Stop()

	launchOptions := playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(cfg.Headless),
		Args: []string{
			"--disable-blink-features=AutomationControlled",
			"--no-sandbox",
			"--disable-dev-shm-usage",
		},
	}

	if cfg.Proxy != "" {
		launchOptions.Proxy = &playwright.Proxy{
			Server: cfg.Proxy,
		}
	}

	browser, err := pw.Chromium.Launch(launchOptions)
	if err != nil {
		log.Fatal(err)
	}
	defer browser.Close()

	context, err := browser.NewContext(playwright.BrowserNewContextOptions{
		UserAgent: playwright.String(
			"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36",
		),
		Locale:     playwright.String("ru-RU"),
		TimezoneId: playwright.String("Europe/Moscow"),
		Viewport: &playwright.Size{
			Width:  1366,
			Height: 768,
		},
	})
	if err != nil {
		log.Fatal(err)
	}

	log.Println("Город:", cfg.City)
	log.Println("Адрес доставки:", cfg.Address)
	log.Println("Прокси:", cfg.Proxy)
	log.Println("Headless:", cfg.Headless)

	var allProducts []Product

	for _, category := range categories {
		log.Println("Сбор категории:", category.Name, category.URL)

		page, err := context.NewPage()
		if err != nil {
			log.Println("Ошибка создания страницы:", err)
			continue
		}

		_, err = page.Goto(category.URL, playwright.PageGotoOptions{
			WaitUntil: playwright.WaitUntilStateDomcontentloaded,
			Timeout:   playwright.Float(60000),
		})
		if err != nil {
			log.Println("Ошибка открытия категории:", err)
			_ = page.Close()
			continue
		}

		page.WaitForTimeout(8000)

		html, _ := page.Content()
		if isBlocked(html) {
			log.Println("Сайт вернул блокировку/Forbidden. Проверь другой прокси.")

			if cfg.DebugScreenshots {
				_, _ = page.Screenshot(playwright.PageScreenshotOptions{
					Path:     playwright.String("blocked_" + category.Name + ".png"),
					FullPage: playwright.Bool(true),
				})
			}

			_ = page.Close()
			continue
		}

		for i := 0; i < 5; i++ {
			_, _ = page.Evaluate(`window.scrollTo(0, document.body.scrollHeight)`)
			page.WaitForTimeout(2000)
		}

		if cfg.DebugScreenshots {
			_, _ = page.Screenshot(playwright.PageScreenshotOptions{
				Path:     playwright.String("debug_" + category.Name + ".png"),
				FullPage: playwright.Bool(true),
			})
		}

		products, err := parseProducts(page, category.Name)
		if err != nil {
			log.Println("Ошибка парсинга товаров:", err)
			_ = page.Close()
			continue
		}

		log.Println("Найдено товаров:", len(products))

		allProducts = append(allProducts, products...)

		_ = page.Close()
		time.Sleep(2 * time.Second)
	}

	allProducts = deduplicate(allProducts)

	data, err := json.MarshalIndent(allProducts, "", "  ")
	if err != nil {
		log.Fatal(err)
	}

	if cfg.Output == "" {
		cfg.Output = "products.json"
	}

	err = os.WriteFile(cfg.Output, data, 0644)
	if err != nil {
		log.Fatal(err)
	}

	log.Println("Готово. Всего собрано товаров:", len(allProducts))
	log.Println("Файл:", cfg.Output)
}

func loadConfig(path string) Config {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("Не удалось прочитать конфиг %s: %v", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		log.Fatalf("Ошибка парсинга config.yaml: %v", err)
	}

	if cfg.Output == "" {
		cfg.Output = "products.json"
	}

	if len(cfg.Categories) == 0 {
		log.Fatal("В config.yaml не указаны категории")
	}

	return cfg
}

func parseProducts(page playwright.Page, category string) ([]Product, error) {
	js := `
	() => {
		const result = [];
		const priceRegex = /\d{1,5}(?:[\s\u00A0]?\d{3})*(?:[,.]\d{2})?\s*₽/g;

		const cards = Array.from(document.querySelectorAll('div, article, li')).filter(el => {
			const text = el.innerText || '';
			const rect = el.getBoundingClientRect();

			return text.includes('₽') &&
				rect.width >= 120 &&
				rect.width <= 450 &&
				rect.height >= 180 &&
				rect.height <= 800;
		});

		for (const card of cards) {
			const text = card.innerText || '';
			const lines = text
				.split('\n')
				.map(x => x.trim())
				.filter(Boolean);

			const prices = text.match(priceRegex);
			if (!prices || prices.length === 0) continue;

			const price = prices[0];

			let name = '';

			for (const line of lines) {
				if (line.includes('₽')) continue;
				if (/^\d+[,.]\d+$/.test(line)) continue;
				if (/скид|акци|карт|балл|отзыв|заказ|доставка|в корзину|добав/i.test(line)) continue;
				if (line.length < 8) continue;

				name = line;
				break;
			}

			if (!name) continue;

			result.push({
				name,
				price
			});
		}

		const unique = [];
		const seen = new Set();

		for (const item of result) {
			const key = item.name + '|' + item.price;
			if (seen.has(key)) continue;
			seen.add(key);
			unique.push(item);
		}

		return unique;
	}
	`

	raw, err := page.Evaluate(js)
	if err != nil {
		return nil, err
	}

	items, ok := raw.([]interface{})
	if !ok {
		return nil, nil
	}

	var products []Product

	for _, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		name, _ := m["name"].(string)
		price, _ := m["price"].(string)

		name = cleanName(name)
		price = cleanPrice(price)

		if name == "" || price == "" {
			continue
		}

		products = append(products, Product{
			Category: category,
			Name:     name,
			Price:    price,
		})
	}

	return products, nil
}

func cleanName(name string) string {
	name = strings.TrimSpace(name)

	bad := []string{
		"Хит Ленты",
		"Наша марка",
		"Гарантия качества",
		"Местный продукт",
		"Сделано в Беларуси",
		"ВАУ-находка",
		"Выгодная упаковка",
		"Без глютена",
		"Из нашей пекарни",
		"Цена за 1 шт",
	}

	for _, b := range bad {
		if strings.EqualFold(name, b) {
			return ""
		}
	}

	return name
}

func cleanPrice(price string) string {
	price = strings.ReplaceAll(price, "\n", "")
	price = strings.ReplaceAll(price, "\u00a0", " ")
	price = strings.Join(strings.Fields(price), " ")
	return price
}

func isBlocked(html string) bool {
	lower := strings.ToLower(html)

	return strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "access denied") ||
		strings.Contains(lower, "cloudflare") ||
		strings.Contains(lower, "if you are not a bot")
}

func deduplicate(items []Product) []Product {
	seen := map[string]bool{}
	var result []Product

	for _, item := range items {
		key := item.Category + "|" + item.Name + "|" + item.Price
		if seen[key] {
			continue
		}

		seen[key] = true
		result = append(result, item)
	}

	return result
}
