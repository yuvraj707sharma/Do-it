package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"duit.company/relay/internal/store"
)

const (
	defaultAmadeusBaseURL = "https://api.amadeus.com"
	defaultDuffelBaseURL  = "https://api.duffel.com"
	defaultSerpAPIBaseURL = "https://serpapi.com"
)

// TravelService provides live flight & hotel search, booking hold preparation,
// checkout links, and itinerary persistence across Amadeus, Duffel, and SerpAPI.
type TravelService struct {
	mu                  sync.RWMutex
	httpClient          *http.Client
	store               *store.Store
	amadeusClientID     string
	amadeusClientSecret string
	amadeusBaseURL      string
	amadeusToken        string
	amadeusTokenExp     time.Time
	duffelToken         string
	duffelBaseURL       string
	serpAPIKey          string
	serpBaseURL         string
}

func NewTravelService(st *store.Store) *TravelService {
	return &TravelService{
		httpClient:     DefaultGoogleHTTPClient(),
		store:          st,
		amadeusBaseURL: defaultAmadeusBaseURL,
		duffelBaseURL:  defaultDuffelBaseURL,
		serpBaseURL:    defaultSerpAPIBaseURL,
	}
}

func (s *TravelService) SetStore(st *store.Store) {
	s.mu.Lock()
	s.store = st
	s.mu.Unlock()
}

func (s *TravelService) SetHTTPClient(client *http.Client) {
	if client == nil {
		client = DefaultGoogleHTTPClient()
	}
	s.mu.Lock()
	s.httpClient = client
	s.mu.Unlock()
}

func (s *TravelService) SetCredentials(amadeusID, amadeusSecret, amadeusBase, duffelToken, serpKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.amadeusClientID = strings.TrimSpace(amadeusID)
	s.amadeusClientSecret = strings.TrimSpace(amadeusSecret)
	if strings.TrimSpace(amadeusBase) != "" {
		s.amadeusBaseURL = strings.TrimRight(strings.TrimSpace(amadeusBase), "/")
	}
	s.duffelToken = strings.TrimSpace(duffelToken)
	s.serpAPIKey = strings.TrimSpace(serpKey)
	s.amadeusToken = ""
	s.amadeusTokenExp = time.Time{}
}

func (s *TravelService) SetEndpoint(provider, baseURL string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "amadeus":
		s.amadeusBaseURL = baseURL
		s.amadeusToken = ""
		s.amadeusTokenExp = time.Time{}
	case "duffel":
		s.duffelBaseURL = baseURL
	case "serpapi":
		s.serpBaseURL = baseURL
	}
}

func (s *TravelService) ConfiguredProviders() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	if s.amadeusClientID != "" && s.amadeusClientSecret != "" {
		out = append(out, "Amadeus")
	}
	if s.duffelToken != "" {
		out = append(out, "Duffel")
	}
	if s.serpAPIKey != "" {
		out = append(out, "SerpAPI")
	}
	return out
}

func (s *TravelService) IsConfigured() bool {
	return len(s.ConfiguredProviders()) > 0
}

func (s *TravelService) client() *http.Client {
	s.mu.RLock()
	c := s.httpClient
	s.mu.RUnlock()
	if c == nil {
		return DefaultGoogleHTTPClient()
	}
	return c
}

// Execute runs travel search, location lookup, itinerary persistence, or hold booking creation.
func (s *TravelService) Execute(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	act, _ := params["action"].(string)
	act = strings.ToLower(strings.TrimSpace(act))
	if act == "" {
		if _, ok := params["city"]; ok {
			act = "search_hotels"
		} else if _, ok := params["check_in"]; ok {
			act = "search_hotels"
		} else {
			act = "search_flights"
		}
	}

	switch act {
	case "search_locations", "locations", "resolve_airport":
		kw, _ := params["query"].(string)
		if strings.TrimSpace(kw) == "" {
			kw, _ = params["keyword"].(string)
		}
		if strings.TrimSpace(kw) == "" {
			kw, _ = params["city"].(string)
		}
		return s.searchLocations(ctx, strings.TrimSpace(kw))
	case "search_flights", "flights":
		return s.searchFlights(ctx, params)
	case "search_hotels", "hotels":
		return s.searchHotels(ctx, params)
	case "prepare_booking", "create_hold", "save_itinerary", "book":
		return s.prepareBooking(ctx, userID, params)
	case "list_itineraries", "my_trips", "itineraries":
		return s.listItineraries(ctx, userID)
	default:
		return "", fmt.Errorf("unsupported travel action: %s", actionOrRaw(act))
	}
}

func actionOrRaw(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

func isIATACode(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 3 {
		return false
	}
	for _, r := range s {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
			return false
		}
	}
	return true
}

func (s *TravelService) getAmadeusToken(ctx context.Context) (token, base string, err error) {
	s.mu.Lock()
	cid, csec, baseURL := s.amadeusClientID, s.amadeusClientSecret, s.amadeusBaseURL
	cachedTok, exp := s.amadeusToken, s.amadeusTokenExp
	s.mu.Unlock()

	if cid == "" || csec == "" {
		return "", "", fmt.Errorf("Amadeus credentials not configured")
	}
	if cachedTok != "" && time.Now().Add(30*time.Second).Before(exp) {
		return cachedTok, baseURL, nil
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {cid},
		"client_secret": {csec},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/security/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client().Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("Amadeus auth HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		return "", "", fmt.Errorf("Amadeus returned invalid auth token response")
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 1500
	}
	s.mu.Lock()
	s.amadeusToken = out.AccessToken
	s.amadeusTokenExp = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	s.mu.Unlock()
	return out.AccessToken, baseURL, nil
}

func (s *TravelService) doJSON(ctx context.Context, method, endpoint string, headers map[string]string, payload interface{}) ([]byte, int, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return raw, resp.StatusCode, err
}

func (s *TravelService) resolveIATACode(ctx context.Context, input string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", fmt.Errorf("location/airport code is required")
	}
	if isIATACode(input) {
		return strings.ToUpper(input), nil
	}

	s.mu.RLock()
	hasAmadeus := s.amadeusClientID != "" && s.amadeusClientSecret != ""
	duffelTok, duffelBase := s.duffelToken, s.duffelBaseURL
	s.mu.RUnlock()

	if hasAmadeus {
		tok, base, err := s.getAmadeusToken(ctx)
		if err == nil {
			endpoint := fmt.Sprintf("%s/v1/reference-data/locations?subType=CITY,AIRPORT&keyword=%s&page[limit]=5", base, url.QueryEscape(input))
			raw, code, rErr := s.doJSON(ctx, http.MethodGet, endpoint, map[string]string{"Authorization": "Bearer " + tok}, nil)
			if rErr == nil && code >= 200 && code < 300 {
				var out struct {
					Data []struct {
						IATACode string `json:"iataCode"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &out) == nil && len(out.Data) > 0 && out.Data[0].IATACode != "" {
					return strings.ToUpper(out.Data[0].IATACode), nil
				}
			}
		}
	}
	if duffelTok != "" {
		endpoint := fmt.Sprintf("%s/places/suggestions?query=%s", duffelBase, url.QueryEscape(input))
		raw, code, rErr := s.doJSON(ctx, http.MethodGet, endpoint, map[string]string{
			"Authorization":  "Bearer " + duffelTok,
			"Duffel-Version": "v2",
		}, nil)
		if rErr == nil && code >= 200 && code < 300 {
			var out struct {
				Data []struct {
					IATACode string `json:"iata_code"`
				} `json:"data"`
			}
			if json.Unmarshal(raw, &out) == nil && len(out.Data) > 0 && out.Data[0].IATACode != "" {
				return strings.ToUpper(out.Data[0].IATACode), nil
			}
		}
	}
	return "", fmt.Errorf("could not resolve IATA airport/city code for %q (provide 3-letter IATA code like DEL, BOM, BLR or configure AMADEUS/DUFFEL credentials)", input)
}

func (s *TravelService) searchLocations(ctx context.Context, keyword string) (string, error) {
	if keyword == "" {
		return "", fmt.Errorf("keyword or city name is required")
	}
	s.mu.RLock()
	hasAmadeus := s.amadeusClientID != "" && s.amadeusClientSecret != ""
	duffelTok, duffelBase := s.duffelToken, s.duffelBaseURL
	s.mu.RUnlock()

	if hasAmadeus {
		tok, base, err := s.getAmadeusToken(ctx)
		if err == nil {
			endpoint := fmt.Sprintf("%s/v1/reference-data/locations?subType=CITY,AIRPORT&keyword=%s&page[limit]=8", base, url.QueryEscape(keyword))
			raw, code, rErr := s.doJSON(ctx, http.MethodGet, endpoint, map[string]string{"Authorization": "Bearer " + tok}, nil)
			if rErr == nil && code >= 200 && code < 300 {
				var out struct {
					Data []struct {
						Name     string `json:"name"`
						SubType  string `json:"subType"`
						IATACode string `json:"iataCode"`
						Address  struct {
							CityName    string `json:"cityName"`
							CountryName string `json:"countryName"`
						} `json:"address"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &out) == nil && len(out.Data) > 0 {
					var sb strings.Builder
					sb.WriteString("Matching Airports & Cities:\n")
					for _, loc := range out.Data {
						sb.WriteString(fmt.Sprintf("- %s (%s): %s, %s [%s]\n", loc.IATACode, loc.SubType, loc.Name, loc.Address.CountryName, loc.Address.CityName))
					}
					return strings.TrimSpace(sb.String()), nil
				}
			}
		}
	}
	if duffelTok != "" {
		endpoint := fmt.Sprintf("%s/places/suggestions?query=%s", duffelBase, url.QueryEscape(keyword))
		raw, code, rErr := s.doJSON(ctx, http.MethodGet, endpoint, map[string]string{
			"Authorization":  "Bearer " + duffelTok,
			"Duffel-Version": "v2",
		}, nil)
		if rErr == nil && code >= 200 && code < 300 {
			var out struct {
				Data []struct {
					Name     string `json:"name"`
					Type     string `json:"type"`
					IATACode string `json:"iata_code"`
					CityName string `json:"city_name"`
				} `json:"data"`
			}
			if json.Unmarshal(raw, &out) == nil && len(out.Data) > 0 {
				var sb strings.Builder
				sb.WriteString("Matching Airports & Cities:\n")
				for _, loc := range out.Data {
					sb.WriteString(fmt.Sprintf("- %s (%s): %s (%s)\n", loc.IATACode, loc.Type, loc.Name, loc.CityName))
				}
				return strings.TrimSpace(sb.String()), nil
			}
		}
	}
	return "", fmt.Errorf("travel location lookup requires AMADEUS_CLIENT_ID/SECRET or DUFFEL_API_TOKEN")
}

func googleFlightsLink(origin, dest, depDate, retDate string) string {
	q := fmt.Sprintf("Flights from %s to %s on %s", origin, dest, depDate)
	if retDate != "" {
		q += " returning " + retDate
	}
	return "https://www.google.com/travel/flights?q=" + url.QueryEscape(q)
}

func googleHotelsLink(city, checkIn, checkOut string) string {
	q := fmt.Sprintf("Hotels in %s %s to %s", city, checkIn, checkOut)
	return "https://www.google.com/travel/hotels?q=" + url.QueryEscape(strings.TrimSpace(q))
}

func (s *TravelService) searchFlights(ctx context.Context, params map[string]interface{}) (string, error) {
	originRaw, _ := params["origin"].(string)
	destRaw, _ := params["destination"].(string)
	depDate, _ := params["departure_date"].(string)
	if strings.TrimSpace(depDate) == "" {
		depDate, _ = params["date"].(string)
	}
	retDate, _ := params["return_date"].(string)
	currency, _ := params["currency"].(string)
	if strings.TrimSpace(currency) == "" {
		currency = "INR"
	} else {
		currency = strings.ToUpper(strings.TrimSpace(currency))
	}
	adults, ok := asInt(params["adults"])
	if !ok || adults <= 0 {
		adults = 1
	}

	originRaw = strings.TrimSpace(originRaw)
	destRaw = strings.TrimSpace(destRaw)
	depDate = strings.TrimSpace(depDate)
	retDate = strings.TrimSpace(retDate)
	if originRaw == "" || destRaw == "" || depDate == "" {
		return "", fmt.Errorf("origin, destination, and departure_date (YYYY-MM-DD) are required")
	}

	searchURL := googleFlightsLink(originRaw, destRaw, depDate, retDate)
	s.mu.RLock()
	hasAmadeus := s.amadeusClientID != "" && s.amadeusClientSecret != ""
	duffelTok, duffelBase := s.duffelToken, s.duffelBaseURL
	serpKey, serpBase := s.serpAPIKey, s.serpBaseURL
	s.mu.RUnlock()

	if !hasAmadeus && duffelTok == "" && serpKey == "" {
		return fmt.Sprintf("Live flight inventory API is not configured yet (add AMADEUS_CLIENT_ID + AMADEUS_CLIENT_SECRET, DUFFEL_API_TOKEN, or SERPAPI_API_KEY in server config for live prices/holds).\nSearch link: %s", searchURL), nil
	}

	if hasAmadeus {
		origCode, err := s.resolveIATACode(ctx, originRaw)
		if err != nil {
			return "", err
		}
		destCode, err := s.resolveIATACode(ctx, destRaw)
		if err != nil {
			return "", err
		}
		tok, base, err := s.getAmadeusToken(ctx)
		if err != nil {
			return "", err
		}
		endpoint := fmt.Sprintf("%s/v2/shopping/flight-offers?originLocationCode=%s&destinationLocationCode=%s&departureDate=%s&adults=%d&currencyCode=%s&max=5",
			base, url.QueryEscape(origCode), url.QueryEscape(destCode), url.QueryEscape(depDate), adults, url.QueryEscape(currency))
		if retDate != "" {
			endpoint += "&returnDate=" + url.QueryEscape(retDate)
		}
		raw, code, err := s.doJSON(ctx, http.MethodGet, endpoint, map[string]string{"Authorization": "Bearer " + tok}, nil)
		if err != nil {
			return "", err
		}
		if code < 200 || code >= 300 {
			return "", fmt.Errorf("Amadeus flight search HTTP %d: %s", code, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Data []struct {
				ID    string `json:"id"`
				Price struct {
					Currency string `json:"currency"`
					Total    string `json:"total"`
				} `json:"price"`
				Itineraries []struct {
					Duration string `json:"duration"`
					Segments []struct {
						CarrierCode string `json:"carrierCode"`
						Number      string `json:"number"`
						Departure   struct {
							IATACode string `json:"iataCode"`
							At       string `json:"at"`
						} `json:"departure"`
						Arrival struct {
							IATACode string `json:"iataCode"`
							At       string `json:"at"`
						} `json:"arrival"`
					} `json:"segments"`
				} `json:"itineraries"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		if len(out.Data) == 0 {
			return fmt.Sprintf("No live flight offers found for %s -> %s on %s.\nSearch link: %s", origCode, destCode, depDate, searchURL), nil
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Live Flights (%s -> %s, %s):\n", origCode, destCode, depDate))
		for i, o := range out.Data {
			var legStr string
			if len(o.Itineraries) > 0 && len(o.Itineraries[0].Segments) > 0 {
				segs := o.Itineraries[0].Segments
				first := segs[0]
				last := segs[len(segs)-1]
				legStr = fmt.Sprintf("%s%s %s(%s)->%s(%s) | %d stop(s) | %s",
					first.CarrierCode, first.Number, first.Departure.IATACode, first.Departure.At,
					last.Arrival.IATACode, last.Arrival.At, len(segs)-1, o.Itineraries[0].Duration)
			}
			sb.WriteString(fmt.Sprintf("%d. %s %s — %s\n", i+1, o.Price.Currency, o.Price.Total, legStr))
		}
		sb.WriteString("Compare / Book: " + googleFlightsLink(origCode, destCode, depDate, retDate))
		return sb.String(), nil
	}

	if duffelTok != "" {
		origCode, err := s.resolveIATACode(ctx, originRaw)
		if err != nil {
			return "", err
		}
		destCode, err := s.resolveIATACode(ctx, destRaw)
		if err != nil {
			return "", err
		}
		slices := []map[string]string{{"origin": origCode, "destination": destCode, "departure_date": depDate}}
		if retDate != "" {
			slices = append(slices, map[string]string{"origin": destCode, "destination": origCode, "departure_date": retDate})
		}
		passengers := make([]map[string]string, 0, adults)
		for i := 0; i < adults; i++ {
			passengers = append(passengers, map[string]string{"type": "adult"})
		}
		reqBody := map[string]interface{}{
			"data": map[string]interface{}{
				"slices":     slices,
				"passengers": passengers,
			},
		}
		raw, code, err := s.doJSON(ctx, http.MethodPost, duffelBase+"/air/offer_requests?return_offers=true", map[string]string{
			"Authorization":  "Bearer " + duffelTok,
			"Duffel-Version": "v2",
		}, reqBody)
		if err != nil {
			return "", err
		}
		if code < 200 || code >= 300 {
			return "", fmt.Errorf("Duffel flight search HTTP %d: %s", code, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Data struct {
				Offers []struct {
					ID            string `json:"id"`
					TotalAmount   string `json:"total_amount"`
					TotalCurrency string `json:"total_currency"`
					Owner         struct {
						Name string `json:"name"`
					} `json:"owner"`
					Slices []struct {
						Duration string `json:"duration"`
						Segments []struct {
							DepartingAt string `json:"departing_at"`
							ArrivingAt  string `json:"arriving_at"`
							Origin      struct {
								IATACode string `json:"iata_code"`
							} `json:"origin"`
							Destination struct {
								IATACode string `json:"iata_code"`
							} `json:"destination"`
						} `json:"segments"`
					} `json:"slices"`
				} `json:"offers"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", err
		}
		if len(out.Data.Offers) == 0 {
			return fmt.Sprintf("No Duffel flight offers found for %s -> %s on %s.", origCode, destCode, depDate), nil
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Live Flights (%s -> %s, %s):\n", origCode, destCode, depDate))
		limit := len(out.Data.Offers)
		if limit > 5 {
			limit = 5
		}
		for i := 0; i < limit; i++ {
			o := out.Data.Offers[i]
			segInfo := ""
			if len(o.Slices) > 0 && len(o.Slices[0].Segments) > 0 {
				segs := o.Slices[0].Segments
				segInfo = fmt.Sprintf("%s(%s)->%s(%s) | %d stop(s)",
					segs[0].Origin.IATACode, segs[0].DepartingAt, segs[len(segs)-1].Destination.IATACode, segs[len(segs)-1].ArrivingAt, len(segs)-1)
			}
			sb.WriteString(fmt.Sprintf("%d. %s %s (%s) — %s | OfferID: %s\n", i+1, o.TotalCurrency, o.TotalAmount, o.Owner.Name, segInfo, o.ID))
		}
		sb.WriteString("Compare / Book: " + googleFlightsLink(origCode, destCode, depDate, retDate))
		return sb.String(), nil
	}

	// SerpAPI Google Flights
	endpoint := fmt.Sprintf("%s/search.json?engine=google_flights&departure_id=%s&arrival_id=%s&outbound_date=%s&currency=%s&adults=%d&api_key=%s",
		serpBase, url.QueryEscape(strings.ToUpper(originRaw)), url.QueryEscape(strings.ToUpper(destRaw)), url.QueryEscape(depDate), url.QueryEscape(currency), adults, url.QueryEscape(serpKey))
	if retDate != "" {
		endpoint += "&return_date=" + url.QueryEscape(retDate)
	}
	raw, code, err := s.doJSON(ctx, http.MethodGet, endpoint, nil, nil)
	if err != nil {
		return "", err
	}
	if code < 200 || code >= 300 {
		return "", fmt.Errorf("SerpAPI flights HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var out struct {
		BestFlights []struct {
			Price         int `json:"price"`
			TotalDuration int `json:"total_duration"`
			Flights       []struct {
				Airline      string `json:"airline"`
				FlightNumber string `json:"flight_number"`
			} `json:"flights"`
		} `json:"best_flights"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.BestFlights) == 0 {
		return fmt.Sprintf("No flights found via Google Flights for %s -> %s on %s.\nLink: %s", originRaw, destRaw, depDate, searchURL), nil
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Live Flights (%s -> %s, %s):\n", originRaw, destRaw, depDate))
	for i, f := range out.BestFlights {
		if i >= 5 {
			break
		}
		carrier := "Flight"
		if len(f.Flights) > 0 {
			carrier = strings.TrimSpace(f.Flights[0].Airline + " " + f.Flights[0].FlightNumber)
		}
		sb.WriteString(fmt.Sprintf("%d. %s %d — %s (%d min)\n", i+1, currency, f.Price, carrier, f.TotalDuration))
	}
	sb.WriteString("Compare / Book: " + searchURL)
	return sb.String(), nil
}

func (s *TravelService) searchHotels(ctx context.Context, params map[string]interface{}) (string, error) {
	city, _ := params["city"].(string)
	if strings.TrimSpace(city) == "" {
		city, _ = params["destination"].(string)
	}
	checkIn, _ := params["check_in"].(string)
	if strings.TrimSpace(checkIn) == "" {
		checkIn, _ = params["departure_date"].(string)
	}
	checkOut, _ := params["check_out"].(string)
	if strings.TrimSpace(checkOut) == "" {
		checkOut, _ = params["return_date"].(string)
	}
	currency, _ := params["currency"].(string)
	if strings.TrimSpace(currency) == "" {
		currency = "INR"
	} else {
		currency = strings.ToUpper(strings.TrimSpace(currency))
	}
	adults, ok := asInt(params["adults"])
	if !ok || adults <= 0 {
		adults = 1
	}

	city = strings.TrimSpace(city)
	checkIn = strings.TrimSpace(checkIn)
	checkOut = strings.TrimSpace(checkOut)
	if city == "" || checkIn == "" || checkOut == "" {
		return "", fmt.Errorf("city, check_in (YYYY-MM-DD), and check_out (YYYY-MM-DD) are required")
	}

	searchURL := googleHotelsLink(city, checkIn, checkOut)
	s.mu.RLock()
	hasAmadeus := s.amadeusClientID != "" && s.amadeusClientSecret != ""
	duffelTok := s.duffelToken
	serpKey, serpBase := s.serpAPIKey, s.serpBaseURL
	s.mu.RUnlock()

	if !hasAmadeus && duffelTok == "" && serpKey == "" {
		return fmt.Sprintf("Live hotel inventory API is not configured yet (add AMADEUS_CLIENT_ID + AMADEUS_CLIENT_SECRET, DUFFEL_API_TOKEN, or SERPAPI_API_KEY in server config for live room rates).\nSearch link: %s", searchURL), nil
	}

	if hasAmadeus {
		cityCode, err := s.resolveIATACode(ctx, city)
		if err != nil {
			return "", err
		}
		tok, base, err := s.getAmadeusToken(ctx)
		if err != nil {
			return "", err
		}
		listURL := fmt.Sprintf("%s/v1/reference-data/locations/hotels/by-city?cityCode=%s", base, url.QueryEscape(cityCode))
		rawList, code, err := s.doJSON(ctx, http.MethodGet, listURL, map[string]string{"Authorization": "Bearer " + tok}, nil)
		if err != nil {
			return "", err
		}
		if code < 200 || code >= 300 {
			return "", fmt.Errorf("Amadeus hotel directory HTTP %d: %s", code, strings.TrimSpace(string(rawList)))
		}
		var hList struct {
			Data []struct {
				HotelID string `json:"hotelId"`
				Name    string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawList, &hList); err != nil || len(hList.Data) == 0 {
			return fmt.Sprintf("No hotels returned for %s (%s).\nSearch link: %s", city, cityCode, searchURL), nil
		}
		var ids []string
		for i, h := range hList.Data {
			if i >= 10 {
				break
			}
			ids = append(ids, h.HotelID)
		}
		offersURL := fmt.Sprintf("%s/v3/shopping/hotel-offers?hotelIds=%s&checkInDate=%s&checkOutDate=%s&adults=%d&currency=%s",
			base, url.QueryEscape(strings.Join(ids, ",")), url.QueryEscape(checkIn), url.QueryEscape(checkOut), adults, url.QueryEscape(currency))
		rawOffers, oCode, err := s.doJSON(ctx, http.MethodGet, offersURL, map[string]string{"Authorization": "Bearer " + tok}, nil)
		if err != nil {
			return "", err
		}
		if oCode < 200 || oCode >= 300 {
			return "", fmt.Errorf("Amadeus hotel offers HTTP %d: %s", oCode, strings.TrimSpace(string(rawOffers)))
		}
		var offers struct {
			Data []struct {
				Hotel struct {
					Name string `json:"name"`
				} `json:"hotel"`
				Offers []struct {
					Price struct {
						Currency string `json:"currency"`
						Total    string `json:"total"`
					} `json:"price"`
				} `json:"offers"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawOffers, &offers); err != nil {
			return "", err
		}
		if len(offers.Data) == 0 {
			return fmt.Sprintf("No available hotel rates found in %s for %s to %s.\nSearch link: %s", city, checkIn, checkOut, searchURL), nil
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Live Hotels in %s (%s to %s):\n", city, checkIn, checkOut))
		for i, h := range offers.Data {
			if i >= 5 {
				break
			}
			price := "Rate unavailable"
			if len(h.Offers) > 0 {
				price = h.Offers[0].Price.Currency + " " + h.Offers[0].Price.Total
			}
			sb.WriteString(fmt.Sprintf("%d. %s — %s\n", i+1, h.Hotel.Name, price))
		}
		sb.WriteString("Compare / Book: " + searchURL)
		return sb.String(), nil
	}

	if duffelTok != "" {
		return fmt.Sprintf("Hotel search with Duffel requires geo coordinates or place lookup; open live comparison link:\n%s", searchURL), nil
	}

	// SerpAPI Google Hotels
	endpoint := fmt.Sprintf("%s/search.json?engine=google_hotels&q=%s&check_in_date=%s&check_out_date=%s&adults=%d&currency=%s&api_key=%s",
		serpBase, url.QueryEscape("Hotels in "+city), url.QueryEscape(checkIn), url.QueryEscape(checkOut), adults, url.QueryEscape(currency), url.QueryEscape(serpKey))
	raw, code, err := s.doJSON(ctx, http.MethodGet, endpoint, nil, nil)
	if err != nil {
		return "", err
	}
	if code < 200 || code >= 300 {
		return "", fmt.Errorf("SerpAPI hotels HTTP %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Properties []struct {
			Name          string  `json:"name"`
			OverallRating float64 `json:"overall_rating"`
			RatePerNight  *struct {
				Lowest string `json:"lowest"`
			} `json:"rate_per_night"`
			Link string `json:"link"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.Properties) == 0 {
		return fmt.Sprintf("No hotel properties found for %s (%s to %s).\nLink: %s", city, checkIn, checkOut, searchURL), nil
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Live Hotels in %s (%s to %s):\n", city, checkIn, checkOut))
	for i, p := range out.Properties {
		if i >= 5 {
			break
		}
		rate := "See site"
		if p.RatePerNight != nil && p.RatePerNight.Lowest != "" {
			rate = p.RatePerNight.Lowest + "/night"
		}
		sb.WriteString(fmt.Sprintf("%d. %s (%.1f★) — %s\n", i+1, p.Name, p.OverallRating, rate))
	}
	sb.WriteString("Compare / Book: " + searchURL)
	return sb.String(), nil
}

func (s *TravelService) prepareBooking(ctx context.Context, userID string, params map[string]interface{}) (string, error) {
	title, _ := params["title"].(string)
	title = strings.TrimSpace(title)
	origin, _ := params["origin"].(string)
	dest, _ := params["destination"].(string)
	city, _ := params["city"].(string)
	dateStr, _ := params["departure_date"].(string)
	if strings.TrimSpace(dateStr) == "" {
		dateStr, _ = params["check_in"].(string)
	}
	retStr, _ := params["return_date"].(string)
	if strings.TrimSpace(retStr) == "" {
		retStr, _ = params["check_out"].(string)
	}
	offerID, _ := params["offer_id"].(string)
	bookingURL, _ := params["booking_url"].(string)
	priceNote, _ := params["price"].(string)

	if title == "" {
		if city != "" {
			title = fmt.Sprintf("Hotel stay in %s (%s)", city, dateStr)
		} else if origin != "" && dest != "" {
			title = fmt.Sprintf("Trip %s -> %s (%s)", origin, dest, dateStr)
		} else {
			title = "Saved Travel Itinerary"
		}
	}
	if strings.TrimSpace(bookingURL) == "" {
		if city != "" {
			bookingURL = googleHotelsLink(city, dateStr, retStr)
		} else if origin != "" && dest != "" {
			bookingURL = googleFlightsLink(origin, dest, dateStr, retStr)
		}
	}

	s.mu.RLock()
	duffelTok, duffelBase := s.duffelToken, s.duffelBaseURL
	st := s.store
	s.mu.RUnlock()

	// If Duffel live hold is requested with an offer_id + passenger details, create an unpaid booking hold cleanly.
	holdRef := ""
	if strings.TrimSpace(offerID) != "" && duffelTok != "" {
		firstName, _ := params["passenger_first_name"].(string)
		lastName, _ := params["passenger_last_name"].(string)
		email, _ := params["passenger_email"].(string)
		if firstName != "" && lastName != "" && email != "" {
			reqBody := map[string]interface{}{
				"data": map[string]interface{}{
					"type":            "hold",
					"selected_offers": []string{strings.TrimSpace(offerID)},
					"passengers": []map[string]interface{}{
						{
							"id":          "pas_0",
							"given_name":  firstName,
							"family_name": lastName,
							"email":       email,
						},
					},
				},
			}
			raw, code, err := s.doJSON(ctx, http.MethodPost, duffelBase+"/air/orders", map[string]string{
				"Authorization":  "Bearer " + duffelTok,
				"Duffel-Version": "v2",
			}, reqBody)
			if err != nil {
				return "", fmt.Errorf("Duffel hold booking failed: %w", err)
			}
			if code < 200 || code >= 300 {
				return "", fmt.Errorf("Duffel hold booking HTTP %d: %s", code, strings.TrimSpace(string(raw)))
			}
			var ord struct {
				Data struct {
					ID               string `json:"id"`
					BookingReference string `json:"booking_reference"`
					PaymentStatus    struct {
						PriceGuaranteeExpiresAt string `json:"price_guarantee_expires_at"`
					} `json:"payment_status"`
				} `json:"data"`
			}
			if json.Unmarshal(raw, &ord) == nil && ord.Data.ID != "" {
				holdRef = fmt.Sprintf("PNR %s (Order %s, hold expires %s)", ord.Data.BookingReference, ord.Data.ID, ord.Data.PaymentStatus.PriceGuaranteeExpiresAt)
			}
		}
	}

	if st != nil {
		artID := fmt.Sprintf("trip_%d", time.Now().Unix())
		_ = st.UpsertWorkspaceArtifact(ctx, &store.WorkspaceArtifact{
			UserID:       userID,
			ArtifactType: "travel_itinerary",
			ArtifactID:   artID,
			Title:        title,
			URL:          bookingURL,
		})
	}

	var sb strings.Builder
	sb.WriteString("Saved Travel Plan: " + title)
	if priceNote != "" {
		sb.WriteString("\nQuoted Rate: " + priceNote)
	}
	if holdRef != "" {
		sb.WriteString("\nFlight Hold Created: " + holdRef)
	}
	if bookingURL != "" {
		sb.WriteString("\nCheckout / Booking Link: " + bookingURL)
	}
	return sb.String(), nil
}

func (s *TravelService) listItineraries(ctx context.Context, userID string) (string, error) {
	s.mu.RLock()
	st := s.store
	s.mu.RUnlock()
	if st == nil {
		return "No saved travel itineraries found.", nil
	}
	arts, err := st.ListRecentWorkspaceArtifacts(ctx, userID, 25)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	count := 0
	for _, a := range arts {
		if a != nil && a.ArtifactType == "travel_itinerary" {
			count++
			sb.WriteString(fmt.Sprintf("%d. %s\n   Link: %s\n", count, a.Title, a.URL))
		}
	}
	if count == 0 {
		return "No saved travel itineraries found.", nil
	}
	return "Saved Travel Itineraries:\n" + strings.TrimSpace(sb.String()), nil
}
